# Postmortem: jornada de fallas controladas

Usamos Stock Volcamelli levantado con `docker compose up -d --build` en una notebook, con los datos de prueba. Docker tenía 4 CPU y 7,7 GB.

Provocamos a propósito dos caídas, una por vez, para comprobar que el sistema se comporta como dice [ADR-010](adr/ADR-010-resiliencia.md) y que nos enteramos por el tablero y las alertas de Grafana ([ADR-011](adr/ADR-011-observabilidad.md)), sin entrar a mirar cada contenedor. Para cada una anotamos qué vio el usuario, cuándo y cómo lo detectamos, qué hicimos y qué cambiaríamos.

Las horas de los pasos las anotó el script que corrió cada ensayo. Las de los logs las pasamos a hora de Argentina.

## Resumen

En la caída 1 apagamos una instancia de Inventario con `docker compose stop inventario1` durante 3 minutos, mientras corrían consultas de stock. Para el usuario no hubo impacto, porque de 160.606 consultas ninguna dio error y el p95 fue de 24 ms. La alerta "Servicio caído" saltó a los 81 segundos. Para volver a la normalidad corrimos `docker compose start inventario1`, y la alerta se apagó sola 39 segundos después.

En la 1b matamos el proceso de Inventario con `kill 1` adentro de `inventario2`. Tampoco hubo impacto, porque `inventario1` atendía todo. Lo vimos con `docker compose ps`, y Docker lo volvió a arrancar solo en 5 segundos.

En la caída 2 dejamos RabbitMQ con un evento en camino. Cancelamos una transferencia con Inventario sin escuchar y recreamos RabbitMQ con el evento en la cola. El usuario no vio nada raro, ya que la cancelación respondió `200` en 0,21 s, y lo único fue que la unidad quedó reservada 47 segundos de más. Para esto no hay alerta, así que lo seguimos con `rabbitmqctl list_queues` y los logs de Inventario. RabbitMQ volvió con la cola y el mensaje, e Inventario liberó la reserva un segundo después de que RabbitMQ estuvo listo.

## Caída 1: una instancia de Inventario

### Qué hicimos
1. Dejamos corriendo el generador de carga contra `GET /api/branches/1/stock` con 5 workers durante 6 minutos, para tener tráfico parejo.
2. Al minuto, apagamos `inventario1` con `docker compose stop inventario1`.
3. A los 3 minutos de apagada, la volvimos a levantar con `docker compose start inventario1`.
4. Aparte, para probar el reinicio automático, matamos el proceso de `inventario2` desde adentro del contenedor (`docker compose exec inventario2 kill 1`), como si se hubiera caído, y miramos si Docker lo volvía a arrancar solo.

Mientras tanto, un script anotaba cada 15 segundos el estado de las alertas de Grafana y el `up` de Prometheus de cada instancia.

### Qué esperábamos
Esperábamos que NGINX dejara de mandarle pedidos a `inventario1` y que todo fuera a `inventario2`, sin errores para el usuario salvo, como mucho, algún pedido en el momento del corte ([ADR-012](adr/ADR-012-balanceo-de-carga.md)). La alerta "Servicio caído" tenía que saltar al minuto. Al volver la instancia, NGINX tenía que repartir otra vez entre las dos y la alerta apagarse. Con el proceso muerto, `restart: unless-stopped` debía levantar el contenedor en unos segundos.

### Línea temporal
| Hora | Qué pasó |
|---|---|
| 14:10:06 | Arranca el generador con 5 workers durante 6 minutos. NGINX reparte entre las dos instancias |
| 14:11:06 | `docker compose stop inventario1`. A las 14:11:08 está apagada |
| 14:11:25 | Prometheus ya marca `inventario1` caída (`up` = 0) y la alerta "Servicio caído" pasa a pendiente |
| 14:12:27 | La alerta se dispara para `inventario1`, 81 segundos después de apagarla. `inventario2` atiende todas las consultas, unas 460 por segundo |
| 14:14:08 | `docker compose start inventario1` |
| 14:14:17 | Prometheus la ve de vuelta |
| 14:14:49 | La alerta vuelve a normal |
| 14:15:50 | NGINX vuelve a repartir mitad y mitad, 233 consultas por segundo a cada instancia |
| 14:16:07 | Termina el generador |
| 14:17:07 | `docker compose exec inventario2 kill 1` |
| 14:17:12 | Docker vuelve a arrancar el contenedor solo (su cuenta de reinicios pasa de 0 a 1) |
| 14:17:24 | `inventario2` vuelve a estar sana |

### Impacto
El usuario no notó nada. El generador hizo 160.606 consultas en los 6 minutos, a 446 por segundo, y ninguna falló. El p95 del gateway fue de 25 ms antes del corte, de 23 y 24 ms con una sola instancia y de 23 ms después. La consulta más lenta tardó 1,05 segundos, y creemos que fue en el momento del corte, cuando NGINX todavía no sabía que `inventario1` no estaba.

Con `kill 1` tampoco hubo impacto. No había carga corriendo, y si la hubiera habido, `inventario1` la habría atendido esos 17 segundos.

### Detección
La alerta "Servicio caído" pasó a pendiente a los 19 segundos y se disparó a los 81. Eso coincide con lo que configuramos. Prometheus consulta cada 5 segundos, Grafana evalúa cada 30 y la alerta espera un minuto entero antes de dispararse, para no saltar por un corte de segundos. Cuando la instancia volvió, la alerta se apagó en 39 segundos. Durante el corte, el panel "Estado de las instancias de Inventario" mostraba `inventario1` en 0, y el de pedidos por instancia mostraba todo el tráfico en `inventario2`.

El reinicio por `kill 1` fue tan rápido que no llegó a disparar la alerta, que espera un minuto. Lo vimos con `docker compose ps` y con la cuenta de reinicios del contenedor.

### Respuesta
No tuvimos que hacer nada para que el usuario no lo notara, porque lo resolvió NGINX. Para volver a tener dos instancias alcanzó con `docker compose start inventario1`, y el proceso muerto lo levantó Docker sin que hiciéramos nada.

### Causa
La provocamos nosotros, apagando la instancia a mano y matando el proceso. En un caso real sería un error del servicio o de la máquina.

## Caída 2: RabbitMQ con un evento en camino

### Qué hicimos
1. Creamos una transferencia de 1 Harina 000 de Córdoba Centro a Nueva Córdoba. Quedó `RESERVADA`.
2. Apagamos las dos instancias de Inventario, para que nadie consumiera el evento.
3. Cancelamos la transferencia. Transferencias la cancela de su lado y publica `TrasladoCancelado`, que queda esperando en la cola de Inventario.
4. Recreamos el contenedor de RabbitMQ con `docker compose up -d --force-recreate --no-deps rabbitmq`, como pasaría al actualizarlo.
5. Levantamos Inventario y miramos si la reserva se liberaba.

### Qué esperábamos
RabbitMQ guarda las colas y los mensajes en su volumen y tiene un `hostname` fijo, así que esperábamos que la cola y el mensaje sobrevivieran a recrearlo y que Inventario liberara la reserva apenas se conectara ([ADR-010](adr/ADR-010-resiliencia.md)).

### Línea temporal
| Hora | Qué pasó |
|---|---|
| 14:17:48 | Disponible de Harina 000 en Córdoba Centro: 310 |
| 14:17:51 | Transferencia creada, `RESERVADA`. Disponible: 309 |
| 14:17:51 | `docker compose stop inventario1 inventario2` |
| 14:17:55 | Cancelar responde `200` en 0,21 segundos y la transferencia queda `CANCELADA` |
| 14:18:00 | `q.inventario.TrasladoCancelado` tiene 1 mensaje y ningún consumidor |
| 14:18:01 | `docker compose up -d --force-recreate --no-deps rabbitmq` |
| 14:18:17 | `docker compose start inventario1 inventario2`. Inventario no se puede conectar a RabbitMQ, que todavía está arrancando, y reintenta cada 5 segundos |
| 14:18:40 | RabbitMQ termina de arrancar, 39 segundos después de recrearlo |
| 14:18:41 | Inventario procesa el `TrasladoCancelado` |
| 14:18:42 | Disponible: 310 otra vez |
| 14:20:23 | La cola está vacía y tiene 2 consumidores, uno por instancia. La transferencia sigue `CANCELADA` |

### Impacto
El usuario no vio nada raro, porque la cancelación respondió enseguida, sin esperar a Inventario ni a RabbitMQ. Lo único fue que la unidad siguió reservada 47 segundos después de cancelar, hasta que Inventario procesó el evento, y en ese rato no se podía usar en otra transferencia.

### Detección
Para esto no hay alerta, y nos parece bien, porque un mensaje esperando en la cola no es un error. Lo seguimos con `rabbitmqctl list_queues` y con los logs. Si Inventario hubiera estado apagado más de un minuto, habría saltado "Servicio caído" por las dos instancias.

El `list_queues` que corrimos 16 segundos después de recrear RabbitMQ no mostró nada, porque RabbitMQ todavía estaba arrancando. Que el mensaje sobrevivió se ve en el log de Inventario, que lo procesó un segundo después de que RabbitMQ terminó de arrancar, habiendo estado apagado durante toda la cancelación.

### Respuesta
No hicimos nada. Inventario se reconectó solo y procesó el mensaje.

### Causa
La provocamos nosotros. Si RabbitMQ no está cuando Transferencias publica, el evento queda marcado en la transferencia y se vuelve a publicar ([ADR-016](adr/ADR-016-comunicacion-entre-servicios.md)). Este ensayo prueba la otra parte, que un evento que ya llegó a la cola no se pierda.

## Qué aprendimos y qué cambiamos

Con dos instancias, perder una no se nota. No hubo ni un error en 160.606 consultas y el p95 no se movió. Si hubiéramos tenido una sola instancia, durante esos 3 minutos nadie habría podido consultar el stock.

El reinicio automático alcanza cuando se cae un proceso, porque Docker lo volvió a arrancar en 5 segundos sin que hiciéramos nada. Si el contenedor se apaga a mano con `docker compose stop`, Docker no lo levanta, y eso es lo que queremos.

Las alertas tardan algo más de un minuto en saltar. Lo elegimos así para no recibir alertas por cortes de segundos. Lo que falta es que le avisen a alguien, porque hoy hay que tener Grafana abierto para verlas ([ADR-011](adr/ADR-011-observabilidad.md)).

RabbitMQ tarda unos 40 segundos en arrancar, pero Docker lo muestra como andando desde el primer segundo. Inventario y Transferencias lo esperan bien porque reintentan, pero nosotros lo miramos antes de tiempo. Por eso le sumamos a RabbitMQ un chequeo de salud en `docker-compose.yml`, y los servicios que lo usan arrancan cuando está sano. Cuando lo volvimos a recrear, `docker compose ps` lo mostró `starting` hasta que quedó sano a los 54 segundos.
