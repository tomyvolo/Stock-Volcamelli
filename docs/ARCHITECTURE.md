# Arquitectura de Stock Volcamelli

## 1. Descripción general

Stock Volcamelli lleva el inventario de una empresa con varias sucursales: qué productos hay, cuánto stock tiene cada sucursal y las transferencias de mercadería entre sucursales.

Lo armamos con microservicios. El frontend en React habla únicamente con un API Gateway, y el gateway reparte cada pedido a uno de estos cuatro servicios:

| Servicio | Qué hace | Base |
|---|---|---|
| Usuarios | Usuarios con su rol y su sucursal, y login | MySQL |
| Sucursales | Alta, modificación y consulta de sucursales, con su dirección | MySQL |
| Inventario | Catálogo de productos, stock por sucursal, reservas, movimientos y ajustes manuales | MySQL |
| Transferencias | Transferencias entre sucursales y pedido del traslado a Rumbo | MongoDB |

Cada servicio es dueño de sus datos y nadie lee la base de otro. Cuando un servicio necesita la respuesta de otro en el momento, se comunican por HTTP, y cuando no la necesita, por eventos en RabbitMQ.

Además nos integramos con otros dos grupos. A uno le ofrecemos consultar nuestro catálogo y stock (sección 9), y del otro usamos Rumbo, su servicio de traslados, en cada transferencia (secciones 8 y 9).

Encima de esto sumamos dos funcionalidades: un asistente en el frontend que opera el sistema conversando, y la actualización de las pantallas en tiempo real. Para eso hay tres servicios más (Asistente, servidor MCP y Tiempo Real), que describimos en la sección 12.

Los diagramas están en [diagramas/contexto.md](diagramas/contexto.md) y [diagramas/contenedores.md](diagramas/contenedores.md).

## 2. Tecnologías

| Parte | Qué usamos |
|---|---|
| Backend de los servicios | Go con Gin para la API HTTP y GORM para MySQL. Transferencias usa el driver oficial de MongoDB para Go |
| API Gateway | Go con Gin, hecho por nosotros |
| Frontend | React con Vite, servido por NGINX |
| Bases de datos | MySQL 8.4 (un contenedor por servicio) y MongoDB |
| Mensajería | RabbitMQ |
| Autenticación | JWT firmado con HS256 (`golang-jwt`) y contraseñas guardadas con bcrypt |
| Balanceo de Inventario | NGINX |
| Búsqueda del catálogo | Solr ([ADR-006](adr/ADR-006-busqueda.md)) |
| Caché | Memcached ([ADR-007](adr/ADR-007-cache.md)) |
| Observabilidad | Logs guardados con GORM en un MySQL de logs, Prometheus y Grafana ([ADR-011](adr/ADR-011-observabilidad.md)) |
| Asistente | Servidor MCP con el SDK oficial para Go y un modelo de lenguaje por API compatible con OpenAI ([ADR-018](adr/ADR-018-asistente.md)) |
| Tests | Tests unitarios de Go de cada capa (controllers con `httptest`, services con los repositorios mock y los middlewares del gateway), de integración contra las bases de cada servicio, de contrato contra Rumbo y Vitest en el frontend ([TESTS.md](TESTS.md)) |
| Pruebas de carga | Un generador de carga propio en Go, con un worker pool ([ADR-013](adr/ADR-013-capacidad-y-costos.md)) |
| Para levantar todo | Docker Compose |

Elegimos Go para todos los servicios y para el gateway, así todo el equipo trabaja con el mismo lenguaje y las mismas librerías.

## 3. API Gateway

El gateway es la única puerta de entrada al sistema para nuestro frontend. El grupo que consume nuestro catálogo no pasa por acá, porque usa Inventario publicado en la nube con su API key (sección 9). Lo hicimos nosotros en Go con Gin y no tiene lógica de negocio ni base de datos. Se encarga de cuatro cosas.

Lo primero que hace es controlar el tráfico. Acepta hasta 300 pedidos por minuto de cada IP, y los que sobran reciben `429` con `Retry-After` y no llegan a ningún servicio. Este control va antes que el del token, así también frena a quien prueba contraseñas en el login. El detalle está en [ADR-010](adr/ADR-010-resiliencia.md).

Después valida el token. Todos los pedidos, salvo el login, tienen que traer un JWT en `Authorization: Bearer <token>`, y el gateway verifica la firma y que no esté vencido. Si eso falla, responde `401` y el pedido no llega a ningún servicio. El token lo emite Usuarios en el login.

También controla los permisos por rol. Si el rol del usuario no puede hacer esa operación, responde `403`; por ejemplo, un `VENDEDOR` no puede hacer ajustes de stock. Al servicio le pasa el id, el rol y la sucursal del usuario, que saca del token, en los headers `X-User-ID`, `X-User-Role` y `X-User-Branch`. El control por sucursal (por ejemplo, que la transferencia pase por la sucursal del vendedor) lo hace cada servicio, porque para eso necesita los datos del pedido.

Por último, redirige cada pedido al servicio que corresponde según la ruta:

| Ruta | Servicio |
|---|---|
| `/api/auth/*`, `/api/create-users`, `/api/users/*` | Usuarios |
| `/api/branches/{id}/stock`, `/api/branches/{id}/products/*` | Inventario (por NGINX) |
| `/api/branches/*` (el resto) | Sucursales |
| `/api/products/*` | Inventario (por NGINX) |
| `/api/transfers/*` | Transferencias |
| `/api/assistant/*` | Asistente |
| `/api/events` | Tiempo Real (conexión que queda abierta) |

Inventario corre con dos instancias. Delante de ellas hay un NGINX interno que reparte los pedidos entre las dos y, si una falla, le manda todo a la otra. Tanto el gateway como Transferencias llegan a Inventario a través de ese NGINX. El detalle está en [ADR-012](adr/ADR-012-balanceo-de-carga.md).

Las llamadas entre servicios no pasan por el gateway, sino que van directo de un servicio al otro.

## 4. Los servicios

### Usuarios
Guarda los usuarios con su email, contraseña (hasheada), rol y sucursal. Hace el login y emite el JWT, que dura 1 hora y lleva el id del usuario, su email, su rol y su sucursal. Si a un usuario le cambian el rol o la sucursal, el cambio se aplica cuando vuelve a hacer login. Hay tres roles:

| Rol | Sucursal | Qué puede hacer |
|---|---|---|
| `DIRECTOR` | Ninguna | Todo, en todas las sucursales: transferencias, ajustes, usuarios de cualquier rol, sucursales y productos |
| `ADMIN_SUCURSAL` | Una | Lo del vendedor, más ajustes de stock en su sucursal y alta de vendedores de su sucursal |
| `VENDEDOR` | Una | Consulta todo. Crea y cancela las transferencias que salen de su sucursal o llegan a ella |

El alta de usuarios es `POST /api/create-users`, con nombre, email, contraseña, rol y sucursal. El gateway solo la deja pasar con el token de un `DIRECTOR` o un `ADMIN_SUCURSAL`, y Usuarios controla el resto de las reglas. El admin solo crea vendedores de su sucursal, el admin y el vendedor necesitan sucursal y el director no lleva, y el email no se puede repetir (`409`). La contraseña se guarda hasheada con bcrypt y nunca se devuelve.

Solo el director puede cambiarle el rol o la sucursal a un usuario (`PUT /api/users/{id}`, con rol y sucursal), con las mismas reglas que en el alta, o borrarlo (`DELETE /api/users/{id}`). Nadie puede borrarse a sí mismo, así siempre queda un director. Un usuario borrado no puede volver a hacer login, pero el token que ya tenía sigue valiendo hasta que vence, como mucho una hora.

Todos los usuarios pueden ver la lista de usuarios de la empresa con su nombre, email, rol y sucursal (`GET /api/users`), y filtrarla por sucursal (`GET /api/users?branchId=3`). La contraseña nunca sale de Usuarios. Esa lista se guarda en caché ([ADR-007](adr/ADR-007-cache.md)).

### Sucursales
Guarda las sucursales con su nombre y dirección. La dirección hace falta porque Rumbo la pide para cada traslado. Los datos de las sucursales los guardamos en caché, porque casi nunca cambian y los piden todas las pantallas y Transferencias en cada transferencia ([ADR-007](adr/ADR-007-cache.md)).

En el frontend hay una sección de sucursales con los datos de cada una, que se traen de Sucursales, y un panel con todos los usuarios de la empresa y la sucursal de cada uno, que se trae de Usuarios.

### Inventario
Es el servicio que publicamos. Guarda los productos, el stock de cada producto en cada sucursal y los movimientos, porque cada cambio de stock queda registrado con su motivo.

Del stock guarda dos números, el total y lo reservado. El disponible es la diferencia entre los dos, y es el que mostramos y el que se usa para decidir si una transferencia se puede hacer. Las unidades reservadas siguen estando en la sucursal, pero ya están comprometidas en una transferencia que todavía no llegó a destino.

Tiene tres tipos de operaciones. Las primeras son las consultas del catálogo y del stock, que usan nuestro frontend y el otro grupo, y la del historial de movimientos de un producto en una sucursal (`GET /api/branches/{id}/products/{id}/movements`). La búsqueda por texto (`GET /api/products/search`) la usa solo nuestro frontend y la resuelve Solr ([ADR-006](adr/ADR-006-busqueda.md)).

Después están los ajustes manuales de stock (`POST /api/branches/{id}/products/{id}/adjustments`, con tipo `ENTRADA` o `SALIDA`, cantidad y motivo), que los hace el director o el admin de esa sucursal, por ejemplo cuando llega mercadería o hay una rotura. El alta y los cambios de productos (`POST /api/products` y `PUT /api/products/{id}`) los hace solo el director.

Por último están las reservas, que solo las usa Transferencias para reservar unidades en el origen (`POST /internal/reservations`) y para liberar la reserva de una transferencia que quedó `FALLIDA` (`POST /internal/reservations/{transferId}/release`). Las rutas `/internal` no pasan por el gateway, porque Transferencias las llama directo por el NGINX de Inventario. Cuando el traslado termina, Inventario se entera por RabbitMQ. Si le llega `TrasladoCompletado`, confirma la reserva y mueve las unidades al destino, y si le llega `TrasladoCancelado`, la libera. Las dos instancias escuchan la misma cola, así que cada evento lo procesa una sola.

El stock nunca puede quedar negativo, y eso lo controlan tanto el código como la base.

En la nube, donde Inventario está publicado solo para el otro grupo, están únicamente las operaciones del contrato, o sea las cuatro consultas y aumentar o reducir el stock, y trabajan sobre una base que es solo del otro grupo. Como ahí no hay gateway que controle los roles, el ajuste de nuestro frontend, el alta de productos, las reservas y la búsqueda no existen ahí.

### Transferencias
Guarda cada transferencia con su estado y su historial. Es el único servicio que habla con Rumbo, así que es el que reserva los traslados, sigue cada uno hasta que termina y le reenvía las cancelaciones de los usuarios. El flujo completo está en la sección 8.

## 5. Arquitectura interna de cada servicio

| Servicio | Estilo | Por qué |
|---|---|---|
| Usuarios | Capas | Es casi todo alta, baja y consulta |
| Sucursales | Capas | Igual que Usuarios |
| Inventario | Capas | Tiene reglas (stock no negativo, reservas, transacciones), pero solo habla con su base, RabbitMQ y Solr |
| Transferencias | Hexagonal | Depende de tres cosas externas que pueden cambiar o fallar: Inventario, Sucursales y Rumbo |
| Asistente, servidor MCP y Tiempo Real | Sin capas | Son chicos, no tienen base ni reglas de negocio propias: reciben, llaman a otro y devuelven |

Los servicios en capas se dividen en controllers (reciben el HTTP), services (la lógica) y repositories (la base), y los repositories se usan a través de interfaces, con un mock para los tests.

En Transferencias, la lógica de la transferencia (los estados y cuándo se confirma o se libera una reserva) queda en el centro y no conoce a nadie de afuera. Lo externo se conecta con adaptadores: uno para Rumbo, uno para Inventario, uno para Sucursales, uno para MongoDB y uno para RabbitMQ. De esta forma, si Rumbo cambia su contrato, solo tocamos su adaptador, y además en los tests podemos reemplazar a Rumbo por uno falso.

La decisión completa, con la estructura de carpetas de cada servicio, está en [ADR-002](adr/ADR-002-arquitectura-interna.md).

## 6. Datos y comunicación

Cada MySQL corre en su propio contenedor, y las dos instancias de Inventario comparten el MySQL de Inventario. Transferencias guarda cada transferencia en MongoDB como un solo documento, con su historial de estados adentro. El detalle está en [ADR-015](adr/ADR-015-persistencia.md).

Estas son las comunicaciones entre servicios:

| De | A | Cómo | Para qué |
|---|---|---|---|
| Transferencias | Sucursales | HTTP | Traer nombre y dirección de origen y destino |
| Transferencias | Inventario | HTTP, por NGINX | Reservar las unidades y, si falló, liberar |
| Inventario | Sucursales | HTTP | Validar la sucursal en un ajuste |
| Transferencias | Inventario | Eventos `TrasladoCompletado` y `TrasladoCancelado` (RabbitMQ) | Confirmar o liberar la reserva |
| Transferencias | Rumbo | HTTP, en segundo plano | Reservar el traslado, seguirlo y cancelarlo |
| Inventario | Su indexador | Evento `ProductoActualizado` (RabbitMQ) | Actualizar Solr |
| Inventario | Tiempo Real | Evento `StockActualizado` (RabbitMQ) | Actualizar las pantallas |
| Transferencias | Tiempo Real | Evento `TransferenciaActualizada` (RabbitMQ) | Actualizar las pantallas |
| Asistente | Servidor MCP | HTTP (MCP) | Ejecutar las herramientas que pide el modelo |
| Servidor MCP | Gateway | HTTP, con el token del usuario | Consultar y crear como lo haría el usuario |

Las llamadas HTTP internas tienen un timeout de 2 segundos. Las que esperan a otras llamadas tienen más: el gateway espera 5 segundos al crear o cancelar una transferencia y 30 al asistente, el asistente espera 7 al servidor MCP y el servidor MCP 6 al gateway. La tabla completa está en [ADR-010](adr/ADR-010-resiliencia.md). Cada servicio publica sus eventos apenas guarda el cambio. Inventario los procesa una sola vez aunque lleguen repetidos, los confirma con ACK manual y, si un mensaje no se puede procesar, lo manda a una cola de errores. El detalle está en [ADR-016](adr/ADR-016-comunicacion-entre-servicios.md).

## 7. Flujo principal: consulta de stock

El flujo principal es la consulta del stock disponible de una sucursal (`GET /api/branches/{branchId}/stock`). La usan todas las pantallas y es lo que le ofrecemos al otro grupo ([docs/contracts/README.md](contracts/README.md)).

1. El cliente hace login en Usuarios, a través del gateway, y recibe el JWT.
2. Con el token, pide el stock de la sucursal. El gateway valida el token y el rol, le asigna al pedido un TrackID y lo reenvía a NGINX con el TrackID y los datos del usuario en los headers.
3. NGINX manda el pedido a una de las dos instancias de Inventario. Si una no conecta en 1 segundo, prueba con la otra.
4. Inventario lee su MySQL y devuelve, para cada producto de la sucursal, el disponible, que es el total menos lo reservado. Con `?lowStock=true` devuelve solo los que tienen 5 unidades o menos.
5. El gateway devuelve la respuesta con el header `X-Track-ID`. El gateway e Inventario guardan sus logs con ese TrackID, y NGINX lo registra junto con la instancia que atendió el pedido.

Si las dos instancias de Inventario están caídas o no responden en 2 segundos, el gateway responde `503`, y nunca un stock en cero. La consulta no depende de Sucursales, porque Inventario guarda solo el id de cada sucursal.

## 8. Transferencia entre sucursales

Cuando un usuario crea la transferencia, las unidades quedan reservadas en el origen, y recién pasan al destino cuando Rumbo informa que el traslado llegó. Si el traslado se rechaza, se cancela o no se realiza, la reserva se libera y el origen vuelve a tener esas unidades disponibles.

1. El usuario elige producto, cantidad, sucursal de origen y de destino. Si quiere, indica a qué hora quiere que llegue y agrega observaciones para el retiro o la entrega.
2. Transferencias le pide a Sucursales el nombre y la dirección de las dos sucursales.
3. Transferencias le pide a Inventario que reserve las unidades en el origen. Si no hay stock disponible suficiente, Inventario lo rechaza.
4. El usuario ve el resultado enseguida, que es la transferencia reservada o el motivo por el que no se pudo.
5. En segundo plano, Transferencias le consulta a Rumbo qué franjas tienen lugar y reserva la que contiene la hora pedida. Si esa no tiene lugar o no se pidió hora, reserva la primera con lugar. Rumbo responde en el momento y la transferencia queda programada con esa franja.
6. Cada 60 segundos, Transferencias le consulta a Rumbo qué cambió. Mientras el camión viaja, mostramos que el traslado está en curso y, si hay demora, también la mostramos.
7. Cuando el traslado llega, Transferencias publica `TrasladoCompletado` e Inventario pasa el stock, restando en el origen y sumando en el destino. Si el traslado se rechaza, se cancela o no se realiza, publica `TrasladoCancelado` e Inventario libera la reserva.

Mientras el traslado no esté en curso, la transferencia se puede cancelar, y Rumbo aplica la cancelación en el momento.

Por ejemplo, si se transfieren 4 unidades desde una sucursal que tiene 10 a otra que tiene 2:

| Momento | Origen: total / reservado / disponible | Destino |
|---|---|---|
| Se crea la transferencia | 10 / 4 / 6 | 2 |
| Mientras el traslado está programado o en curso | 10 / 4 / 6 | 2 |
| Si el traslado llega | 6 / 0 / 6 | 6 |
| Si se rechaza, se cancela o no se realiza | 10 / 0 / 10 | 2 |

Los estados de una transferencia son estos:

| Estado | Qué significa |
|---|---|
| `SIN_STOCK` | El origen no tenía stock disponible suficiente. No se reservó nada |
| `FALLIDA` | Inventario no respondió a tiempo. Si llegó a reservar, la reserva se libera |
| `RESERVADA` | Las unidades están reservadas y todavía no reservamos el traslado en Rumbo |
| `PROGRAMADA` | Rumbo reservó el traslado y hay una franja de llegada comprometida |
| `EN_CURSO` | El camión está viajando |
| `COMPLETADA` | El traslado llegó. Inventario pasa el stock al destino al procesar el evento |
| `RECHAZADA` | Rumbo no pudo reservar el traslado o no pudimos mandarle el pedido a tiempo. La reserva se liberó |
| `CANCELADA` | La transferencia se canceló. La reserva se liberó |
| `NO_REALIZADA` | Rumbo no pudo hacer el traslado o lo interrumpió. La reserva se liberó |

## 9. Integración con otros grupos

Al otro grupo le ofrecemos consultar el catálogo y el stock disponible de Inventario, es decir, listar productos, ver un producto, ver el stock de una sucursal y el stock de un producto en una sucursal. También puede aumentar y reducir el stock de un producto en una sucursal. Llama directo a Inventario publicado en la nube, sin pasar por el gateway, con una API key en el header `X-API-Key`. En la nube corre solo Inventario con su MySQL, y esa base es del otro grupo, así que lo que cambia ahí no toca el stock de nuestro sistema. El contrato está en [contracts/README.md](contracts/README.md) y la decisión en [ADR-017](adr/ADR-017-contrato-propio.md).

De Rumbo usamos toda la funcionalidad de su contrato, que es pedir el token, consultar qué franjas tienen lugar, reservar un traslado en una franja, consultar qué cambió en cada viaje y cancelar un traslado.

Con Rumbo habla solo Transferencias y siempre en segundo plano, así que si Rumbo no responde nadie se queda esperando. Cómo traducimos sus estados y qué hacemos con cada error está en [ADR-009](adr/ADR-009-consumo-de-rumbo.md).

## 10. Observabilidad

Cada pedido tiene un único TrackID desde que entra al gateway. Lo genera el gateway, se lo pasa a los servicios en el header `X-Track-ID` y lo devuelve en la respuesta. Los servicios no generan uno propio, sino que pasan ese mismo en cada llamada a otro servicio y en los eventos de RabbitMQ.

Todos los servicios guardan sus logs con GORM en la tabla `app_logs` de un MySQL aparte, que es solo para logs. Cada fila tiene el TrackID, el servicio que la escribió (`stage`), el nivel y el mensaje. Los logs se guardan en segundo plano, en tandas de hasta 100 o cada 1 segundo, así ningún pedido espera a que se guarde su log. Grafana lee esa tabla con un usuario de solo lectura. La traza de un pedido son sus logs, y filtrando por su TrackID se ve por qué servicios pasó, en qué orden, cuánto tardó cada paso y en cuál falló.

Cada servicio expone sus métricas en `GET /metrics`, con el contador `requests_total` y el histograma `request_duration_seconds`, los dos por ruta y código de respuesta. Además, Usuarios y Sucursales cuentan los aciertos y fallos de la caché, Inventario cuenta los mensajes que manda a la cola de errores, y Transferencias cuenta los errores de Rumbo y las aperturas del circuit breaker.

Prometheus junta las métricas y Grafana las muestra en un tablero junto con los logs y las trazas. Grafana arranca con cinco alertas ya cargadas, que son servicio caído, Inventario con errores, Inventario lento, Rumbo no responde y cola de errores con mensajes. El objetivo de servicio lo pusimos sobre lo que publicamos, y es que el 99 % de las consultas del contrato salgan sin error y el 95 % tarden menos de 500 ms. El detalle está en [ADR-011](adr/ADR-011-observabilidad.md).

## 11. Qué pasa cuando algo falla

Cada falla afecta solo a lo que depende de esa pieza. Lo más importante, que es consultar stock y lo que publicamos, depende solo de Inventario y su MySQL.

Todas las llamadas tienen timeout, y las que hacen los usuarios no se reintentan solas, así que si algo falla el usuario lo ve enseguida. Los procesos de fondo, en cambio, sí reintentan solos. Los de Transferencias lo hacen en su vuelta siguiente, y la publicación de eventos y la actualización de Solr reintentan esperando cada vez más. Además, las operaciones se pueden repetir sin duplicar efectos. Si RabbitMQ no está, los eventos de Transferencias quedan marcados y salen cuando vuelve.

Con Rumbo, cada llamada se intenta hasta 3 veces (esperando 1 y 2 segundos entre intentos) y usamos un circuit breaker, que después de 5 fallas seguidas deja de llamarlo por 30 segundos.

Si un contenedor se cierra, Docker lo vuelve a arrancar solo (`restart: unless-stopped`). Los datos están en volúmenes, así que sobreviven aunque se recree un contenedor, y RabbitMQ también conserva sus colas y los mensajes que estaban esperando.

Si se cae Memcached, Usuarios y Sucursales leen de MySQL. Si se cae Solr, lo único que deja de andar es la búsqueda. Y si se cae Usuarios, los que ya tienen token siguen trabajando.

La tabla completa de qué sigue andando cuando se cae cada pieza está en [ADR-010](adr/ADR-010-resiliencia.md). Cuánta carga aguanta el sistema y cuánto cuesta tenerlo andando está en [ADR-013](adr/ADR-013-capacidad-y-costos.md).

## 12. Asistente y tiempo real

El frontend tiene un chat donde el usuario hace preguntas en lenguaje natural ("¿qué productos tienen stock bajo en Nueva Córdoba?") o pide crear una transferencia. El servicio Asistente le manda la pregunta a un modelo de lenguaje junto con las herramientas disponibles, y las ejecuta a través de un servidor MCP. El servidor MCP no tiene IA. Cada herramienta es una llamada a nuestra API por el gateway con el token del usuario, así que el asistente puede hacer exactamente lo mismo que el usuario. Antes de crear una transferencia, el usuario la tiene que confirmar en el chat. El detalle está en [ADR-018](adr/ADR-018-asistente.md).

Para el tiempo real, el servicio Tiempo Real consume de RabbitMQ los cambios de stock y de estado de las transferencias, y se los manda al frontend por una conexión que queda abierta (Server-Sent Events en `/api/events`). Así, cuando Rumbo informa que un traslado salió o llegó, la pantalla se actualiza sola. El detalle está en [ADR-019](adr/ADR-019-tiempo-real.md).

## 13. Decisiones de arquitectura

| Decisión | ADR vigente | Reemplazó a |
|---|---|---|
| D1 Límites de los servicios | [ADR-014](adr/ADR-014-limites-de-servicios.md) | [ADR-001](adr/ADR-001-limites-de-servicios.md) |
| D2 Arquitectura interna | [ADR-002](adr/ADR-002-arquitectura-interna.md) | |
| D3 Persistencia | [ADR-015](adr/ADR-015-persistencia.md) | [ADR-003](adr/ADR-003-persistencia-inicial.md) |
| D4 Consistencia y concurrencia | [ADR-004](adr/ADR-004-consistencia-y-concurrencia.md) | |
| D5 Comunicación entre servicios | [ADR-016](adr/ADR-016-comunicacion-entre-servicios.md) | [ADR-005](adr/ADR-005-comunicacion-inicial.md) |
| D6 Búsqueda | [ADR-006](adr/ADR-006-busqueda.md) | |
| D7 Caché | [ADR-007](adr/ADR-007-cache.md) | |
| D8 Contrato propio | [ADR-017](adr/ADR-017-contrato-propio.md) | [ADR-008](adr/ADR-008-contrato-de-integracion.md) |
| D9 Consumo de Rumbo | [ADR-009](adr/ADR-009-consumo-de-rumbo.md) | |
| D10 Resiliencia | [ADR-010](adr/ADR-010-resiliencia.md) | |
| D11 Observabilidad | [ADR-011](adr/ADR-011-observabilidad.md) | |
| D12 Balanceo de carga | [ADR-012](adr/ADR-012-balanceo-de-carga.md) | |
| D13 Capacidad y costos | [ADR-013](adr/ADR-013-capacidad-y-costos.md) | |
| Asistente con MCP | [ADR-018](adr/ADR-018-asistente.md) | |
| Actualizaciones en tiempo real | [ADR-019](adr/ADR-019-tiempo-real.md) | |

## 14. Limitaciones conocidas y deuda técnica

En esta sección juntamos lo que sabemos que el sistema no resuelve, o resuelve de una forma más simple de lo ideal, y por qué lo aceptamos.

### Del diseño

Transferencias y Tiempo Real corren en una sola instancia. Transferencias hace la consulta de cambios a Rumbo y usa locks en memoria, y Tiempo Real tiene las conexiones abiertas en su memoria, así que con dos instancias habría que coordinarlas. Si hiciera falta, pondríamos un lock en MongoDB para los procesos de fondo y repartiríamos las conexiones entre instancias ([ADR-009](adr/ADR-009-consumo-de-rumbo.md), [ADR-019](adr/ADR-019-tiempo-real.md)).

El gateway, NGINX y el frontend también corren en una sola instancia. Si se caen, Docker los vuelve a arrancar en segundos, y en ese rato el frontend no responde. Para el uso que esperamos alcanza. El gateway no guarda nada propio salvo el contador del control de tráfico, así que, si ese contador pasa a Memcached, se puede duplicar detrás de un balanceador ([ADR-013](adr/ADR-013-capacidad-y-costos.md)).

No hay copias de seguridad de los volúmenes. Es un sistema local para la materia, y si se pierde lo volvemos a crear con los datos de prueba. En la nube, Render y Aiven tienen las suyas. Si hiciera falta, programaríamos un `mysqldump` y un `mongodump` que guarden las copias fuera de la máquina.

Si RabbitMQ no está cuando Inventario publica un evento, después de 4 intentos el evento queda solo en el log de error. Lo aceptamos porque los eventos de Inventario no mueven stock. Un producto que no llegó a Solr se arregla reconstruyendo el índice, y un aviso de stock perdido se arregla recargando la pantalla. Los de Transferencias, que sí mueven stock, quedan marcados y se vuelven a publicar solos ([ADR-016](adr/ADR-016-comunicacion-entre-servicios.md)). Para resolverlo usaríamos la misma marca que usa Transferencias, o una tabla de eventos pendientes.

Un evento de Transferencias que RabbitMQ acepta pero que no llega a ninguna cola se pierde, y la reserva queda activa. Esto pasa solo si la cola de Inventario no existe o no está enlazada, por ejemplo si se borra el volumen de RabbitMQ y Transferencias publica antes de que Inventario se reconecte. Recrear el contenedor ya no alcanza para que pase, porque RabbitMQ guarda las colas en su volumen. Hoy publicamos sin confirmación de RabbitMQ. La solución sería publicar con confirmaciones y `mandatory`, y dejar la marca si RabbitMQ no confirma o devuelve el mensaje ([ADR-016](adr/ADR-016-comunicacion-entre-servicios.md)).

Si Transferencias no puede guardar una transferencia recién reservada y la liberación también falla, la reserva queda huérfana. Para eso tienen que fallar MongoDB e Inventario en el mismo pedido ([ADR-004](adr/ADR-004-consistencia-y-concurrencia.md)). Si hiciera falta, podríamos guardar la liberación pendiente, o tener un proceso que compare las reservas activas con las transferencias.

Todos los que salen a internet por la misma IP comparten los 300 pedidos por minuto del control de tráfico. Para el uso que esperamos alcanza. La IP solo se le cree al NGINX del frontend, así nadie se saltea el límite mandando un encabezado ([ADR-010](adr/ADR-010-resiliencia.md)). Si hiciera falta, subiríamos el límite con `RATE_LIMIT_PER_MINUTE`, o contaríamos por usuario además de por IP.

La sucursal y el rol van en el token, que dura 1 hora y no se puede revocar. Lo aceptamos porque así evitamos consultar Usuarios en cada pedido. La alternativa serían tokens más cortos con renovación, o una lista de tokens revocados en Memcached.

La caché de Usuarios y Sucursales no se borra cuando un dato cambia. Un cambio tarda como mucho 60 segundos en verse, y los permisos no salen de la caché ([ADR-007](adr/ADR-007-cache.md)). Si hiciera falta, borraríamos la clave al guardar.

La búsqueda puede atrasarse hasta 5 segundos, y si se pierde un evento de producto, ese producto queda desactualizado hasta que corremos la reconstrucción a mano. Lo aceptamos porque la búsqueda no es la fuente del stock ([ADR-006](adr/ADR-006-busqueda.md)). Se podría programar la reconstrucción, por ejemplo para que corra cada noche.

Las pantallas no recuperan los avisos de tiempo real que se perdieron durante una desconexión, pero al reconectar recargan los datos y así quedan al día ([ADR-019](adr/ADR-019-tiempo-real.md)). Para recuperarlos habría que numerar los eventos y reenviar los que faltan.

### De la capacidad

Si un servicio se cierra de golpe, se pierde el último segundo de logs, que son los que esperaban en la cola para guardarse. A cambio, ningún pedido espera a que se guarde su log ([ADR-011](adr/ADR-011-observabilidad.md)).

Las pruebas de carga corren en una sola máquina, así que los números sirven para comparar entre corridas y no para saber cuánto aguantaría el sistema en un servidor real. Con 4 CPU para Docker, aguanta unas 500 consultas de stock por segundo dentro del objetivo ([ADR-013](adr/ADR-013-capacidad-y-costos.md)).

Cada instancia de Inventario abre como mucho 50 conexiones a su base, así que entre las dos no pasan las 151 que acepta MySQL. Si llegan más pedidos a la vez, los que sobran esperan a que se libere una conexión. Si sumamos instancias, hay que bajar el tope de cada una.

### De las dependencias externas

Rumbo es de otro grupo, así que no controlamos cuándo está disponible. Si se duerme, se suspende o deja de estar, las transferencias nuevas quedan `RESERVADA` hasta que vuelve, y la alerta "Rumbo no responde" lo avisa. El test de contrato contra el Rumbo real solo pasa con Rumbo andando.

Los estados `EN_CURSO` y `COMPLETADO` los marca a mano un operador de Rumbo, así que el viaje completo no avanza solo y, para mostrarlo, dependemos de que alguien del otro grupo lo marque.

El cupo de cada franja de Rumbo lo comparten todos los grupos. Las transferencias de prueba ocupan lugar, por eso las cancelamos al terminar.

Nos enteramos de los cambios de Rumbo con hasta 60 segundos de atraso, porque Rumbo no avisa y hay que consultarlo, y su contrato pide hacerlo no más de una vez por minuto.

Inventario publicado corre en los planes gratis de Render y de Aiven. Render se duerme a los 15 minutos sin pedidos y Aiven apaga la base si no tiene actividad, así que un cron-job consulta el catálogo cada 10 minutos para mantener los dos despiertos. Si la base se apaga igual, Inventario se reinicia hasta que la base vuelve. Aiven va a dar de baja su MySQL gratis.

El asistente usa el plan gratis de Groq, que tiene un límite de pedidos por minuto y por día. Si se pasa, el chat dice que el asistente no está disponible. El modelo también puede entender mal una pregunta, y por eso, para crear, está la confirmación ([ADR-018](adr/ADR-018-asistente.md)).

### Deuda técnica
- Los procesos de fondo de Transferencias recorren todas las pendientes en cada vuelta. Con muchas transferencias esperando a Rumbo, una vuelta podría tardar más que los 10 segundos que hay entre vueltas.
- Las alertas de [ADR-011](adr/ADR-011-observabilidad.md) se ven en Grafana, pero no avisan por mail ni por Discord, así que alguien tiene que estar mirando.
- Los secretos (contraseñas, la clave de Rumbo, la del modelo) van en el `.env` de cada uno. No usamos un gestor de secretos.
- Localmente todo corre por HTTP, sin HTTPS.
