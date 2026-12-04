# ADR-011 — Observabilidad (D11)

## Estado
Aceptado. Contrastamos los objetivos de servicio con las pruebas de carga de [ADR-013](ADR-013-capacidad-y-costos.md), y se cumplen hasta unas 500 consultas por segundo en la máquina de prueba.

## Contexto
Nuestro flujo principal, la consulta de stock, atraviesa el gateway, NGINX y una de las dos instancias de Inventario, que lee MySQL. Una transferencia pasa además por Transferencias y Sucursales, y sigue viva en procesos de fondo durante días. Cuando algo falla, necesitamos poder seguir un pedido entre servicios y saber en qué servicio y en qué instancia falló. También queremos saber si el sistema anda bien sin tener que mirar log por log, y enterarnos de un problema antes de que nos lo diga un usuario.

## Decisión

### Herramientas
Los logs y las trazas los guarda cada servicio con GORM en la tabla `app_logs` de un MySQL aparte. Para las métricas, cada servicio expone `GET /metrics` con la librería cliente de Prometheus, y Prometheus las consulta cada 5 segundos. El tablero y las alertas están en Grafana, que lee de Prometheus y del MySQL de logs.

Todo corre en contenedores dentro del mismo Docker Compose, y la configuración está en la carpeta `observabilidad/` del repositorio:

```text
observabilidad/
├── prometheus.yml                  → qué servicios consulta Prometheus y cada cuánto
├── mysql/001_schema.sql            → crea la tabla app_logs
├── mysql/002_grafana_reader.sh     → crea el usuario de solo lectura de Grafana, con la clave del .env
└── grafana/
    ├── provisioning/datasources/   → las fuentes Prometheus y MySQL Logs
    ├── provisioning/dashboards/    → le dice a Grafana que cargue el tablero
    ├── provisioning/alerting/      → las alertas
    └── dashboards/stock.json       → el tablero
```

Con esto, al hacer `docker compose up` Grafana arranca con las fuentes de datos, el tablero y las alertas ya cargados, y no hay que configurar nada a mano. El usuario y la clave de Grafana, y la clave del usuario `grafana_reader`, salen del `.env` (`GRAFANA_ADMIN_USER`, `GRAFANA_ADMIN_PASSWORD` y `GRAFANA_MYSQL_PASSWORD`) y no del repositorio.

### TrackID
Cada pedido tiene un único id de correlación, el TrackID, desde que entra al gateway hasta que termina. El único que lo genera es el gateway.

El middleware `AddTrackID` del gateway corre antes que cualquier otra cosa. Genera 16 bytes aleatorios y los escribe como 32 caracteres hexadecimales, y si no puede generarlo responde `500`. Después lo guarda en el contexto de Gin con `ctx.Set("track_id", ...)`, para que el resto del gateway lo lea con `ctx.GetString("track_id")`, y lo devuelve en el header `X-Track-ID` de la respuesta. Así, si el otro grupo o un usuario nos reporta un problema, nos puede pasar el TrackID de ese pedido.

El gateway se lo pasa al servicio en el mismo header `X-Track-ID`, y los servicios nunca generan uno propio. En cada servicio hay un middleware que lo lee del header y lo deja en el contexto, y el servicio lo pasa igual en cada llamada a otro servicio (incluidas las que pasan por NGINX) y en los eventos de RabbitMQ, como un header del mensaje.

Transferencias guarda en cada transferencia el TrackID del pedido que la creó. Todo lo que pasa después con esa transferencia en segundo plano (mandarla a Rumbo, cada cambio de estado, los eventos a Inventario) se registra con ese mismo TrackID, así que su vida completa se sigue con una sola traza.

### Logs
Cada servicio guarda sus logs directo en una tabla de MySQL, y Grafana los lee de ahí.

El MySQL de logs es un contenedor aparte, que usamos solo para esto. No usamos la base de ningún servicio porque los logs se escriben todo el tiempo y le sacarían capacidad al negocio. Cuando el volumen es nuevo, la imagen de MySQL corre `001_schema.sql`, que crea la tabla, y `002_grafana_reader.sh`, que crea un usuario `grafana_reader` que solo puede hacer `SELECT` sobre ella. El segundo es un script y no un archivo SQL porque la clave sale de una variable de entorno, y un `.sql` no puede leerlas. Los datos quedan en un volumen de Docker.

Cada servicio tiene un paquete `logs` con dos funciones. `Connect` abre la conexión con GORM (los datos de conexión llegan por la variable de entorno `MYSQL_DSN`) y corre `AutoMigrate` sobre `app_logs`. `Write(trackID, stage, level, message)` anota el log con la hora del momento y lo deja en una cola en memoria, sin esperar a MySQL. La cola es un channel de Go con lugar para 10.000 logs.

Los logs se guardan en segundo plano. Una goroutine de cada servicio vacía la cola y los inserta en tandas de a 100, o cada 1 segundo si llegan menos, así que ningún pedido espera a que se guarde su log. Al principio no era así: cada `Write` hacía un `INSERT` en el momento y el pedido lo esperaba. Con poca carga eran unos milisegundos, pero con carga era lo que más tardaba de cada pedido, y en la prueba de carga el MySQL de logs se quedó sin conexiones ([ADR-013](ADR-013-capacidad-y-costos.md)). Además tapaba el efecto de la caché, porque una consulta a Sucursales desde Memcached tardaba casi lo mismo que desde MySQL, ya que las dos esperaban el mismo `INSERT` ([ADR-007](ADR-007-cache.md)).

Si el MySQL de logs falla o se queda sin conexiones, la tanda espera como mucho 2 segundos y después cada log de la tanda sale completo por consola con `log.Printf`. Esos logs se pueden ver con `docker compose logs <servicio>`, pero no aparecen en Grafana. Si MySQL está caído tanto tiempo que la cola se llena, los logs nuevos salen directo por consola. En ningún caso el pedido espera.

Cada servicio espera a que el MySQL de logs esté listo antes de arrancar (`depends_on` con `condition: service_healthy` en el Compose), para que los primeros logs ya lleguen a Grafana. Igual, ningún servicio lo necesita para arrancar, porque abre la conexión sin probarla y crea la tabla en segundo plano, reintentando cada 10 segundos. Antes, si el MySQL de logs tardaba más de 2 segundos en responder al arrancar, el servicio se cerraba. Nos pasó con Transferencias con la máquina cargada, y por un MySQL de logs lento todo el sistema se quedaba sin transferencias.

La tabla `app_logs` tiene estas columnas:

| Columna | Qué guarda |
|---|---|
| `id` | Autoincremental |
| `created_at` | Cuándo se escribió el log, con milisegundos |
| `track_id` | El TrackID del pedido. Vacío en los logs que no vienen de un pedido, como el arranque del servicio |
| `stage` | Qué servicio lo escribió: `gateway`, `inventario`, `usuarios`, `sucursales`, `transferencias`, `tiempo-real`, `mcp` o `asistente` |
| `level` | `info`, `warn` o `error` |
| `message` | El texto del log |

La hora de `created_at` la pone el servicio cuando llama a `Write`, y no MySQL al guardarlo. Si la pusiera MySQL, todos los logs de una tanda tendrían la misma hora y la traza se desordenaría. La tabla tiene índices en `created_at`, `track_id` y `stage`, que son las tres formas en que buscamos.

En el mensaje ponemos qué pasó, con los ids del negocio cuando los hay (por ejemplo, `reserva creada para la transferencia 42`), y cuánto tardó cuando el log cierra un paso (`respuesta 201 en 120 ms`). Nunca escribimos contraseñas, tokens ni las credenciales de Rumbo.

### Trazas

La traza distribuida del flujo principal es la de la consulta de Inventario, `GET /api/branches/{branchId}/stock`. El gateway genera un TrackID, lo devuelve en `X-Track-ID` y lo reenvía a través de NGINX, e Inventario usa ese mismo valor en sus logs. Por eso, si buscamos en `app_logs` las filas con ese `track_id`, vemos juntos lo que registraron el gateway e Inventario para ese pedido:

```sql
SELECT created_at, stage, level, message
FROM app_logs
WHERE track_id = '<X-Track-ID de la respuesta>'
ORDER BY created_at, id;
```

En una consulta exitosa aparecen el log del gateway cuando recibe el pedido, el de Inventario con el resultado de la consulta de stock y el del gateway cuando responde. El tiempo que anota Inventario es lo que tardó el controlador en atender la operación, porque los logs no separan cuánto tardó la consulta a MySQL. Si el gateway rechaza el pedido antes de reenviarlo, o el pedido no llega a Inventario, puede faltar la fila de Inventario.

NGINX también recibe el mismo `X-Track-ID`, y escribe `track_id` e `instancia` en su access log. Para saber cuál de las dos instancias atendió un pedido concreto hay que mirar `docker compose logs nginx` y buscar ese TrackID. Ese registro de NGINX no se guarda en `app_logs`, así que no aparece en el panel de logs de Grafana. Lo que sí muestra Grafana son los logs del gateway y de Inventario de ese TrackID, y métricas agregadas por instancia, que no dicen qué instancia atendió un TrackID en particular.

### Métricas
Cada servicio tiene el middleware `RecordMetrics` en su grupo de rutas. El middleware toma la hora, deja que Gin ejecute el controller con `ctx.Next()` y, cuando vuelve, registra dos métricas con las etiquetas `route` (la ruta, por ejemplo `/api/branches/:branchId/stock`) y `status` (el código HTTP):

| Métrica | Tipo | Qué guarda |
|---|---|---|
| `requests_total` | Contador | Cantidad de respuestas |
| `request_duration_seconds` | Histograma | Cuánto tardó cada respuesta |

Con el histograma, Prometheus genera `_bucket`, `_sum` y `_count`, y de ahí sacamos la duración media y el p95. En Usuarios y Sucursales los rangos del histograma empiezan en 0,2 ms, porque sus consultas con caché tardan menos de 1 ms ([ADR-007](ADR-007-cache.md)).

Dejamos `/metrics` y `/health` fuera de ese grupo para no contar las consultas de Prometheus ni los chequeos de Docker.

Prometheus consulta cada instancia por separado y les agrega la etiqueta `instance`, así que los pedidos de las dos instancias de Inventario se pueden ver juntos o por separado sin escribir código extra.

Además, algunos servicios tienen contadores propios, del mismo tipo:

| Servicio | Contador |
|---|---|
| Usuarios y Sucursales | Aciertos, fallos y errores de la caché ([ADR-007](ADR-007-cache.md)) |
| Inventario | Mensajes mandados a la cola de errores (`dead_letters_total`) |
| Transferencias | Fallas de Rumbo (`rumbo_errors_total`, cuenta cada reintento) y aperturas del circuit breaker (`rumbo_circuit_opens_total`) ([ADR-010](ADR-010-resiliencia.md)) |

Los ids del negocio van en los logs y nunca como etiquetas, porque con una etiqueta por transferencia Prometheus guardaría una serie por cada una.

### Tablero
Tenemos un solo tablero en Grafana, con un campo de texto TrackID arriba. Si el campo está vacío se ven todos los logs, y si pegamos un TrackID, los paneles de logs se filtran y muestran la traza de ese pedido del primer paso al último. Las métricas no se filtran y siguen sumando todos los pedidos.

| Panel | De dónde sale |
|---|---|
| Pedidos por segundo, por ruta y código | Prometheus, `requests_total` |
| Duración media y p95 por ruta | Prometheus, `request_duration_seconds` |
| Porcentaje de respuestas `5xx` | Prometheus, `requests_total` |
| Fallos por servicio en el período | Prometheus, `requests_total` con código `5xx`, sumado por servicio |
| Pedidos por instancia de Inventario | Prometheus, `requests_total` por `instance` |
| Estado de las instancias de Inventario (levantada o caída) | Prometheus, `up` de cada instancia |
| Porcentaje de aciertos de la caché | Prometheus, contadores de la caché |
| Consultas a la caché por segundo | Prometheus, contadores de la caché |
| Fallas de Rumbo, aperturas del circuit breaker y mensajes a la cola de errores en los últimos 5 minutos | Prometheus, contadores de negocio |
| Logs del recorrido | MySQL Logs, `app_logs` filtrada por el TrackID |
| Fallo por servicio | MySQL Logs, filas con `level = 'error'`, con su `stage` y su TrackID |

En las consultas SQL el campo de texto se usa como `${track_id:sqlstring}`, que lo pone entre comillas antes de mandarlo a MySQL.

### Objetivos de servicio
Pusimos los objetivos sobre lo que publicamos, porque es lo que usa el otro grupo:

| Objetivo | Valor | Medido en |
|---|---|---|
| Disponibilidad de las consultas del contrato | 99 % de los pedidos responden sin error `5xx` | Ventana de 1 hora |
| Velocidad de las consultas del contrato | 95 % responden en menos de 500 ms | Ventana de 1 hora |

### Alertas
Las alertas están cargadas en el provisioning de Grafana (`observabilidad/grafana/provisioning/alerting/alertas.yml`), así que existen desde que Grafana arranca. Se ven en Alerting > Alert rules, dentro de la carpeta *Stock Volcamelli*, y Grafana las evalúa cada 30 segundos.

| Alerta | Cuándo salta | Para qué |
|---|---|---|
| Servicio caído | Prometheus no puede leer `/metrics` de un servicio durante 1 minuto (`up` en 0). Hay una por servicio, y una por cada instancia de Inventario | Enterarnos de una caída sin mirar los contenedores. Es la que salta en el ensayo de la caída ([POSTMORTEM](../POSTMORTEM.md)) |
| Inventario con errores | Más del 1 % de `5xx` en las consultas del contrato durante 5 minutos | Cuidar el objetivo de disponibilidad |
| Inventario lento | p95 de las consultas del contrato arriba de 500 ms durante 5 minutos | Cuidar el objetivo de velocidad |
| Rumbo no responde | Se abrió el circuit breaker de Rumbo en los últimos 5 minutos | Saber que las transferencias se están acumulando en `RESERVADA` ([ADR-010](ADR-010-resiliencia.md)) |
| Cola de errores con mensajes | Inventario mandó al menos un mensaje a la cola de errores en los últimos 5 minutos | Revisar a mano el evento en RabbitMQ antes de que se olvide |

Los umbrales salen de los objetivos de servicio, y los comprobamos con las pruebas de carga ([ADR-013](ADR-013-capacidad-y-costos.md)). En uso normal no salta ninguna. Si no hay pedidos, las alertas de Inventario quedan en *Normal*, porque sin pedidos no hay errores ni lentitud.

No configuramos un canal de aviso (mail o Discord). El estado de cada alerta se ve en Grafana, y eso es lo que usamos al ensayar las caídas. Para un sistema en uso de verdad habría que agregar uno, porque nadie mira Grafana todo el día.

## Consecuencias
- Son tres contenedores más (Prometheus, Grafana y el MySQL de logs) para levantar en cada entorno.
- Como los logs se guardan en tandas, aparecen en Grafana hasta 1 segundo después de escribirse.
- Si un servicio se cierra de golpe, se pierden los logs que todavía estaban en la cola, que como mucho son los del último segundo. Con un `INSERT` en el momento no se perdía ninguno, pero cada pedido tenía que esperarlo. Preferimos perder un segundo de logs en una caída antes que demorar todos los pedidos.
- Si el MySQL de logs se cae, los logs de ese rato quedan solo en la consola de Docker y no aparecen en Grafana.
- La tabla crece sin límite. Para limpiarla borramos las filas viejas a mano o bajamos el volumen (`docker compose down -v`).
- La traza depende de que cada servicio pase el TrackID en todas sus llamadas y eventos, y de que escriba sus logs. Si alguno se lo olvida, el recorrido se corta ahí. Para evitarlo usamos el mismo middleware y el mismo paquete `logs` en todos los servicios.
- La traza se ve como una lista en orden y no como un árbol. Si algún día hiciéramos llamadas en paralelo, habría que agregar qué paso llamó a cuál.
- Con los resultados de D13 mantenemos los objetivos de p95 menor a 500 ms y menos de 1 % de errores ([ADR-013](ADR-013-capacidad-y-costos.md)).
