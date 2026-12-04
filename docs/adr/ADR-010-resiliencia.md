# ADR-010 — Resiliencia (D10)

## Estado
Aceptado.

## Contexto
El sistema tiene varias piezas que se pueden caer o ponerse lentas: los servicios, cuatro MySQL, MongoDB, RabbitMQ, Solr, Memcached, NGINX y Rumbo, que además es de otro grupo y no controlamos. Si no hacemos nada, una pieza lenta puede trabar a las que la llaman, y esas a las suyas, hasta que se cae todo.

Queremos que cada falla afecte solo lo que depende de esa pieza, y que lo más importante (consultar stock y lo que le ofrecemos al otro grupo) dependa de la menor cantidad de piezas posible, que en este caso son solo Inventario y su MySQL.

## Decisión

### Timeouts
Ninguna llamada espera para siempre. Estos son los timeouts que usamos:

| Llamada | Timeout |
|---|---|
| Entre nuestros servicios (HTTP) | 2 segundos |
| Gateway a Transferencias, al crear o cancelar | 5 segundos |
| Servidor MCP al gateway | 6 segundos |
| NGINX a Inventario | 1 segundo para conectar con una instancia |
| Usuarios y Sucursales a Memcached | 100 ms |
| Inventario a Solr | 2 segundos |
| Transferencias a Rumbo | 5 segundos |
| Consultas a MySQL y MongoDB | 2 segundos |

El gateway le da 5 segundos a Transferencias porque Transferencias espera hasta 2 segundos a Inventario y a Sucursales, y el que espera afuera tiene que esperar más que el de adentro. Cuando teníamos 2 segundos en los dos y Inventario no respondía, el gateway cortaba primero y el usuario veía un `503` genérico en lugar de la respuesta de Transferencias.

Los 6 segundos del servidor MCP son un poco más que la ruta más lenta, que es crear una transferencia. El Asistente, a su vez, espera 7 al servidor MCP ([ADR-018](ADR-018-asistente.md)).

NGINX tiene 1 segundo para conectar con una instancia de Inventario, y si no conecta, prueba la otra. Para la respuesta dejamos el timeout que trae NGINX, porque antes corta el de 2 segundos de quien llama.

Con Memcached esperamos solo 100 ms. Si tarda más vamos a MySQL, que con estos datos responde en pocos milisegundos ([ADR-007](ADR-007-cache.md)).

### Reintentos
Lo que pide el usuario no se reintenta solo. Si una llamada interna falla mientras el usuario espera, le respondemos el error enseguida, porque reintentar ahí solo alarga la espera y suma carga a una pieza que ya está mal. La excepción son las consultas que pasan por NGINX, que se reintentan una vez en la otra instancia de Inventario ([ADR-012](ADR-012-balanceo-de-carga.md)).

Cada llamada a Rumbo reintenta con backoff. Si Rumbo no responde, corta la conexión o responde `5xx`, el adaptador lo vuelve a intentar hasta 3 veces, esperando 1 segundo y después 2. Lo hicimos porque Rumbo está en un plan gratis que a veces tarda en despertar o devuelve un `502` suelto, y sin reintento una falla de un segundo nos hacía esperar a la vuelta siguiente del proceso de fondo. Repetir es seguro, porque las consultas no cambian nada y la reserva y la cancelación llevan `Idempotency-Key`, así que Rumbo no las aplica dos veces ([ADR-009](ADR-009-consumo-de-rumbo.md)). No reintentamos los `4xx`, porque ahí el problema es el pedido, ni el `429`, donde respetamos el `Retry-After`. Cada intento fallido cuenta para el circuit breaker, y con el circuito abierto se deja de reintentar. Todas las llamadas a Rumbo salen de los procesos de fondo, así que el usuario no espera estos reintentos, salvo si cancela justo la transferencia que se está mandando (lo explicamos en las consecuencias).

Los procesos de fondo de Transferencias vuelven a probar en su próxima vuelta. Si después de los 3 intentos Rumbo sigue sin responder, o si Inventario no libera una reserva, lo que falló queda pendiente y se intenta de nuevo en la vuelta siguiente, a los 10 segundos.

Publicar un evento (con la conexión a RabbitMQ que hace falta para publicarlo) y actualizar Solr sí reintentan con backoff exponencial, hasta 4 intentos, esperando 1 segundo, después 2 y después 4 entre uno y otro. Los que escuchan una cola, si se corta la conexión con RabbitMQ, vuelven a conectar cada 5 segundos sin límite de intentos, porque no hay nadie esperando la respuesta. Si los 4 fallan, en Transferencias el evento queda marcado en la transferencia y el proceso de fondo lo vuelve a publicar en su vuelta siguiente ([ADR-016](ADR-016-comunicacion-entre-servicios.md)). En Inventario queda en el log de error, y el mensaje de Solr va a la cola de errores.

Cuando el evento sale de un pedido del usuario (crear un producto, crear o cancelar una transferencia), se publica en segundo plano y el usuario recibe la respuesta enseguida. Al principio Transferencias lo publicaba dentro del pedido, y con RabbitMQ caído los reintentos pasaban los 5 segundos del gateway. El usuario veía un `503` aunque la transferencia ya estaba creada, y si volvía a intentar, la creaba dos veces. En Transferencias, además, nadie publica con la transferencia tomada, ni siquiera los procesos de fondo, porque si no, con RabbitMQ caído, un usuario que quiere cancelarla esperaría los reintentos de otro.

Todos estos reintentos se pueden repetir sin efectos duplicados, porque usan el id de la transferencia o del evento ([ADR-016](ADR-016-comunicacion-entre-servicios.md), [ADR-009](ADR-009-consumo-de-rumbo.md)).

Los mensajes de RabbitMQ que no se pueden procesar se rechazan sin reencolar y van a la cola de errores ([ADR-016](ADR-016-comunicacion-entre-servicios.md)).

### Control de tráfico en el gateway
El gateway acepta hasta 300 pedidos por minuto de cada IP. Los que sobran reciben `429` con `Retry-After` (los segundos que faltan para el minuto siguiente) y no llegan a ningún servicio. Así un cliente que manda pedidos de más, por un error o a propósito, no puede saturar a los servicios ni dejar sin lugar a los demás usuarios. 300 por minuto son 5 por segundo, mucho más de lo que genera una persona usando el frontend.

Contamos por minuto del reloj, o sea que al empezar el minuto siguiente todos los contadores vuelven a cero. Es un mapa en memoria con un mutex, y alcanza porque el gateway corre en una sola instancia. El control va antes de validar el token, así también frena a quien prueba contraseñas en el login.

La IP que usamos es la de la conexión. Solo en los pedidos que vienen del NGINX del frontend la tomamos del encabezado `X-Real-IP`, que ese NGINX pisa siempre con la IP real del navegador. Al NGINX lo reconocemos por su nombre en la red de Docker (`TRUSTED_PROXY_HOST=frontend`), porque su IP la asigna Docker. Los encabezados que manda cualquier otro cliente se ignoran. Al principio Gin le creía a `X-Forwarded-For` de cualquiera, y en una revisión externa lograron saltearse el límite cambiando ese encabezado en cada pedido.

El límite sale de la variable `RATE_LIMIT_PER_MINUTE`. En las pruebas de carga la ponemos en `0`, que lo apaga, porque todos los pedidos salen de la misma IP ([ADR-013](ADR-013-capacidad-y-costos.md)). Los `429` se ven en el tablero de Grafana como cualquier otro código de respuesta ([ADR-011](ADR-011-observabilidad.md)).

### Circuit breaker con Rumbo
Rumbo es la única dependencia que no es nuestra, así que es la que más chances tiene de estar caída un buen rato. Para no insistir contra un servicio caído, Transferencias usa un circuit breaker en el adaptador de Rumbo.

Normalmente el circuito está cerrado y las llamadas pasan. Después de 5 fallas seguidas (timeout, error de red o `5xx`) se abre, y durante 30 segundos no llamamos a Rumbo. Los pedidos quedan guardados y se mandan después. Pasados los 30 segundos queda medio abierto y dejamos pasar una sola llamada de prueba, que siempre es la consulta de cambios y nunca un pedido nuevo. Si responde, el circuito se cierra, y si falla, se abre otros 30 segundos.

Los errores de negocio (`422`, `409`) no cuentan como fallas, porque en ese caso Rumbo está andando y el problema es el pedido.

### Qué pasa si se cae cada pieza
| Si se cae… | Qué sigue andando | Qué no |
|---|---|---|
| Una instancia de Inventario | Todo. NGINX manda los pedidos a la otra | Nada |
| Las dos instancias o el MySQL de Inventario | Login, sucursales y ver transferencias. Las transferencias en curso se siguen consultando a Rumbo, y sus eventos esperan en la cola | Stock, catálogo, búsqueda, contrato y crear transferencias: responden `503` |
| Memcached | Todo. Usuarios y Sucursales leen directo de MySQL ([ADR-007](ADR-007-cache.md)) | Nada |
| Solr | Todo menos la búsqueda | La búsqueda responde `502` ([ADR-006](ADR-006-busqueda.md)) |
| RabbitMQ | Todo lo que es HTTP | Los eventos no se pueden publicar (ver abajo) |
| Rumbo | Todo. Las transferencias se crean y quedan `RESERVADA` | Nada avanza con Rumbo hasta que vuelve (ver abajo) |
| Transferencias o MongoDB | Stock, catálogo, búsqueda, contrato, ajustes | Crear y ver transferencias: responden `503` |
| Sucursales | Stock, catálogo, contrato y ver transferencias | Crear transferencias y ajustes, porque necesitan validar la sucursal: responden `503` |
| Usuarios | Todo para quien ya tiene token, porque el gateway valida el JWT solo, con la firma, sin consultar a Usuarios | Iniciar sesión |
| Asistente, servidor MCP o el proveedor del modelo | Todo | El chat responde que el asistente no está disponible ([ADR-018](ADR-018-asistente.md)) |
| Tiempo Real | Todo | Las pantallas no se actualizan solas y el usuario tiene que recargar ([ADR-019](ADR-019-tiempo-real.md)) |
| El MySQL de logs | Todo, sin demorarse, porque los logs se guardan en segundo plano y ningún pedido los espera | Los logs de ese rato no aparecen en Grafana y quedan solo en la consola de Docker ([ADR-011](ADR-011-observabilidad.md)). Lo mismo si en vez de caerse se satura ([ADR-013](ADR-013-capacidad-y-costos.md)) |
| NGINX | Todo lo que no es Inventario | Lo mismo que si se cayeran las dos instancias de Inventario |
| Gateway | Los procesos de fondo (Rumbo y eventos), e Inventario publicado para el otro grupo, que no pasa por el gateway ([ADR-017](ADR-017-contrato-propio.md)) | Todo lo que viene del frontend |

Si se cae RabbitMQ, los eventos de Transferencias quedan marcados y salen solos cuando RabbitMQ vuelve, pero mientras tanto no se mueve el stock de los traslados terminados. Los eventos de productos quedan en el log de error y la búsqueda no se actualiza hasta reconstruir el índice. Los mensajes que ya estaban en las colas no se pierden, porque las colas son durables, los mensajes son persistentes y RabbitMQ guarda todo en su volumen.

Si se cae Rumbo, cada llamada se intenta 3 veces y, después de 5 fallas seguidas, el circuit breaker deja de llamarlo por 30 segundos. Cuando vuelve, los procesos de fondo le mandan lo pendiente solos ([ADR-009](ADR-009-consumo-de-rumbo.md)).

### Si se cae un contenedor
Todos los contenedores del `docker-compose.yml` tienen `restart: unless-stopped`. Si uno se cierra por un error, o se reinicia la máquina o Docker, Docker lo vuelve a arrancar solo. Si lo apagamos nosotros con `docker compose stop`, queda apagado, que es lo que queremos al ensayar una caída. Antes no lo teníamos, y un servicio que se cerraba quedaba caído hasta que alguien lo levantara a mano.

Cada servicio necesita su propia base para arrancar. Si no está, se cierra, y Docker (o Render, en la nube) lo vuelve a arrancar hasta que la base responde. Si la base se cae después, los pedidos que la necesitan fallan por su timeout y, cuando vuelve, el servicio sigue solo. El MySQL de logs es distinto, porque ningún servicio lo necesita para arrancar, y mientras no está los logs salen por consola ([ADR-011](ADR-011-observabilidad.md)).

RabbitMQ tarda unos 40 segundos en aceptar conexiones. Le pusimos un chequeo de salud, e Inventario, Transferencias y Tiempo Real arrancan recién cuando está sano. Antes `docker compose ps` lo mostraba andando desde el primer segundo y los servicios reintentaban hasta poder conectarse. Si RabbitMQ se cae después, los servicios se reconectan solos.

Lo que se guarda sobrevive a que se borre y se vuelva a crear un contenedor (`docker compose up --force-recreate`, o un `--build` después de cambiar el código), porque las bases, Solr, RabbitMQ, Prometheus y Grafana tienen su volumen. RabbitMQ además tiene `hostname: rabbitmq` fijo, porque guarda sus datos en una carpeta con el nombre de la máquina. Con el nombre que inventa Docker, cada contenedor nuevo arrancaba con las colas vacías y perdía los mensajes que esperaban. Memcached no tiene volumen a propósito, porque arranca vacía y se vuelve a llenar ([ADR-007](ADR-007-cache.md)). Solo `docker compose down -v` borra los volúmenes.

En la nube, la base de Inventario Publicado (Aiven) se apagaba si no tenía actividad, e Inventario quedaba reiniciándose. Probamos que Inventario arrancara sin base y respondiera `503` hasta que volviera, pero lo descartamos. En su lugar, un cron-job consulta el catálogo cada 10 minutos y mantiene despiertos a Render y a Aiven, e Inventario sigue funcionando igual que los demás servicios.

Cuando algo responde `503`, el frontend muestra "no disponible por el momento" solo en esa parte de la pantalla, y el resto sigue andando.

Si el que se va es el navegador, porque el usuario cambió de pantalla o cerró la pestaña antes de la respuesta, el gateway no lo cuenta como `503`. Lo anota como información y responde `499`, el código que usa NGINX para eso. Antes lo anotaba como error, y en los logs y en las métricas parecía que Sucursales o Inventario habían fallado cuando en realidad habían respondido bien.

## Alternativas que descartamos
- Reintentar automáticamente las llamadas del usuario (lo decidimos en [ADR-016](ADR-016-comunicacion-entre-servicios.md)). Con un timeout de 2 segundos y tres intentos, el usuario podía esperar 6 segundos para recibir el mismo error, y en el caso de la reserva un reintento podía reservar dos veces.
- Limitar por usuario en lugar de por IP. Con el usuario sacado del token no se puede frenar el login, que es justo donde más sirve, porque ahí todavía no hay token.

## Consecuencias
- Varias personas detrás de la misma IP (por ejemplo, una red de la facultad) comparten los 300 pedidos por minuto. Para el uso que esperamos alcanza, y si no, se sube con la variable.
- Con Rumbo caído, las transferencias se acumulan como `RESERVADA` y esas unidades no se pueden usar. Si pasan más de 24 horas, se rechazan y se liberan.
- Cuando el circuit breaker está abierto, nos enteramos de los cambios de Rumbo con hasta 30 segundos más de atraso.
- Si RabbitMQ está andando pero la cola de Inventario no existe, un evento de Transferencias se puede perder ([ADR-016](ADR-016-comunicacion-entre-servicios.md)).
- El gateway, NGINX y RabbitMQ son una sola instancia cada uno. Si se caen, se pierde una parte grande del sistema hasta que Docker los vuelve a arrancar. Si fue un error son unos segundos, pero si el problema sigue no se arreglan solos.
- Los reintentos a Rumbo se hacen con la transferencia tomada. Si Rumbo no responde y el usuario cancela justo la transferencia que el proceso de fondo le está mandando, su pedido espera a que terminen los intentos, que pueden ser hasta 18 segundos si Rumbo no contesta nada (3 timeouts de 5 segundos y las dos esperas). El gateway corta a los 5 y el usuario ve un error, aunque la cancelación se guarda igual cuando el proceso suelta la transferencia. Pasa solo con esa transferencia y mientras Rumbo está caído, porque después de 5 fallas el circuit breaker deja de llamarlo y el proceso ya no espera.
- No tenemos copias de seguridad de los volúmenes. Si se rompe el disco, o alguien corre `docker compose down -v`, se pierden los datos. En la nube, Render y Aiven tienen las suyas.
- Los timeouts se validaron con las caídas de instancias ([ADR-012](ADR-012-balanceo-de-carga.md)) y con la prueba de carga ([ADR-013](ADR-013-capacidad-y-costos.md)).
