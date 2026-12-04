# Validación del sistema

Acá están las pruebas que hicimos sobre el sistema levantado con Docker Compose. Sirven de respaldo para lo que dicen los ADR, en particular para la validación de D1, D3 y D5 ([ADR-014](adr/ADR-014-limites-de-servicios.md), [ADR-015](adr/ADR-015-persistencia.md) y [ADR-016](adr/ADR-016-comunicacion-entre-servicios.md)), el balanceo ([ADR-012](adr/ADR-012-balanceo-de-carga.md)) y la capacidad ([ADR-013](adr/ADR-013-capacidad-y-costos.md)).

Las secciones 1 a 7 son de la primera validación. De la 8 en adelante están las pruebas de lo que fuimos sumando después: los tests, la caída del MySQL de logs, tiempo real, el asistente, Rumbo real, el frontend, la concurrencia, los eventos, las caídas y la búsqueda, la medición de la caché con el control de tráfico, y la sesión con las alertas, la segunda medición de carga, el test de integración y el ensayo de caídas, el tiempo de cada consulta con y sin caché, y las pantallas por rol. Lo que todavía no corrimos está en la sección 19, junto con lo que tiene que dar.

## 1. Login y alta de usuarios

Con un token de director creamos un vendedor y después hicimos login con ese usuario. La primera vez lo hicimos con un usuario `INTEGRACION`, que era el rol que usaba el grupo consumidor antes de que el contrato pasara a la API key (2.0.0). Ese rol ya no existe, así que repetimos con un vendedor las pruebas de esta sección y de las secciones 2 y 6, y nos dieron los mismos resultados.

| Prueba | Pedido | Resultado |
|---|---|---|
| Login con contraseña incorrecta | `POST /api/auth/login` | `401` `INVALID_CREDENTIALS` |
| El director crea un vendedor | `POST /api/create-users` | `201`, devuelve el usuario sin la contraseña |
| El director crea un usuario con rol `INTEGRACION` | `POST /api/create-users` | `400` `INVALID_REQUEST` "el rol no existe." |
| El mismo email otra vez | `POST /api/create-users` | `409` `EMAIL_TAKEN` |
| Un vendedor intenta crear un usuario | `POST /api/create-users` | `403` `FORBIDDEN` (lo frena el gateway) |
| Un admin de sucursal intenta crear otro admin | `POST /api/create-users` | `403` `FORBIDDEN` (lo frena Usuarios) |
| Un admin de sucursal crea un vendedor de su sucursal | `POST /api/create-users` | `201` |
| Login con el vendedor creado | `POST /api/auth/login` | `200`, con `token` y `expiresIn: 3600` |

## 2. Las cuatro consultas del contrato

Las hicimos con el token de un vendedor, pasando por el gateway. El grupo consumidor hace las mismas consultas directo contra Inventario publicado, con su API key ([contrato](contracts/README.md), sección 14).

| Consulta | Resultado |
|---|---|
| `GET /api/products?page=1&size=3` | `200`, los productos 1, 2 y 3 con `page`, `size` y `total` |
| `GET /api/products/1` | `200`, `Harina 000` de `Molinos del Sur` |
| `GET /api/branches/1/stock` | `200`, el stock disponible de cada producto de la sucursal 1, ordenado por nombre |
| `GET /api/branches/1/stock?lowStock=true` | `200`, solo `Leche entera` con 0 unidades, el único de la sucursal 1 con 5 o menos |
| `GET /api/branches/1/products/1/stock` | `200`, `quantity: 42` (la base tiene 46 en total y 4 reservadas, y la consulta devuelve el disponible) |

Los nombres con tilde llegan bien (`Azúcar`, `Fideos tirabuzón`). Un usuario que creamos por la API con el nombre `José Pérez` quedó guardado en UTF-8 (`4A6F73C3A92050C3A972657A`).

## 3. Errores del contrato

| Prueba | Resultado |
|---|---|
| Producto que no existe (`GET /api/products/99`) | `404` `PRODUCT_NOT_FOUND`, "No existe el producto 99." |
| Sin token | `401` `UNAUTHORIZED`, "token no provisto" |
| Token vencido | `401` `UNAUTHORIZED`, "token inválido o expirado" |
| Página inválida (`?page=abc`) | `400` `INVALID_REQUEST` |

Todos responden con el formato `{code, message}` del contrato.

## 4. Traza de un pedido

Seguimos el pedido `GET /api/branches/1/products/1/stock`, que devolvió `X-Track-ID: b3286fb0051f3505bcd12c387ad3c4c5`.

Esto es lo que quedó en la tabla `app_logs`, que es lo mismo que muestra el panel "Logs del recorrido" de Grafana cuando le ponemos ese TrackID.

| created_at | stage | level | message |
|---|---|---|---|
| 18:22:15.293 | gateway | info | pedido recibido GET /api/branches/1/products/1/stock |
| 18:22:15.300 | inventario | info | stock del producto 1 en la sucursal 1: 42 disponibles (0 ms) |
| 18:22:15.308 | gateway | info | respuesta 200 (15 ms) |

En el log de NGINX (`docker compose logs nginx`) aparece el mismo TrackID junto con la instancia que atendió el pedido.

```text
track_id=b3286fb0051f3505bcd12c387ad3c4c5 instancia=172.19.0.6:8082 status=200 tiempo=0.008 "GET /api/branches/1/products/1/stock HTTP/1.1"
```

NGINX registra la IP de la instancia y no su nombre. Para saber a qué contenedor corresponde cada IP usamos `docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' <contenedor>`. En esta corrida, `172.19.0.6` era `inventario1`.

## 5. Prometheus y Grafana

| Qué | Resultado |
|---|---|
| Prometheus lee las métricas de todos los servicios (`up`) | gateway, usuarios, inventario1 e inventario2 en `1` |
| Fuente "Prometheus" en Grafana | "Successfully queried the Prometheus API" |
| Fuente "MySQL Logs" en Grafana | "Database Connection OK" |
| Tablero | "Stock Volcamelli", cargado solo al arrancar |

## 6. Balanceo y caída de instancias

Todas las consultas son `GET /api/branches/1/stock` con el token de un vendedor. Después lo repetimos y dieron 10 de 10 con `200` con las dos instancias, con `inventario1` apagada y al prenderla de nuevo.

| Paso | Qué hicimos | Resultado |
|---|---|---|
| A | Las dos instancias arriba, 10 consultas | 10 respuestas `200`. NGINX mandó 5 a `inventario1` y 5 a `inventario2`. En Prometheus, las dos en `up = 1` |
| B | `docker compose stop inventario1`, 10 consultas | 10 respuestas `200`, 7 directo a `inventario2` y 3 que NGINX reintentó en `inventario2`. En Prometheus, `inventario1` en `0` e `inventario2` en `1` |
| C | `docker compose stop inventario2` (las dos caídas), 3 consultas | 3 respuestas `503` `SERVICE_UNAVAILABLE` con "El servicio no está disponible. Probá de nuevo en unos minutos.", nunca stock cero ni lista vacía |
| C | Login con las dos instancias caídas | `200`, porque Usuarios no depende de Inventario |
| D | `docker compose start inventario1 inventario2` | A los 31 segundos NGINX volvió a repartir entre las dos (`fail_timeout` de 30 segundos). 10 consultas `200` y las dos en `1` en Prometheus |

En el paso B, NGINX intentó 3 de las consultas primero en `inventario1`; como no pudo conectar, las reintentó en `inventario2`.

## 7. Carga

Los resultados completos están en [ADR-013](adr/ADR-013-capacidad-y-costos.md). Con hasta 50 workers (unas 520 a 590 consultas por segundo) el p95 queda debajo de 130 ms, sin errores. Con 100 workers, algunas corridas tienen entre 1,5 % y 1,8 % de pedidos que pasan los 2 segundos. Lo que pone el límite es la escritura de logs, porque el MySQL de logs llega a su máximo de 151 conexiones y responde `Too many connections`.

Con los logs en segundo plano lo volvimos a medir (sección 16).

## 8. Tests

Corrimos `go test ./...` en cada módulo. El detalle de cada test y cómo correrlos está en [TESTS.md](TESTS.md).

| Módulo | Tests | Qué cubren, entre otras cosas |
|---|---|---|
| gateway | 19 | El control de token y rol (`401` y `403`), el proxy de tiempo real, que un MySQL de logs colgado no frene los pedidos, el `503` de un servicio caído y el control de tráfico por IP |
| usuarios | 40 | Alta y permisos por rol, login, la caché, el hash y el token, y los códigos del controller. 3 son de integración contra MySQL |
| sucursales | 18 | Alta, consultas, la caché, los códigos del controller y la lectura del id de la URL. 2 son de integración contra MySQL |
| inventario | 110 | Los códigos de los tres controllers, reservas, confirmación y liberación, eventos repetidos, ajustes, stock bajo, la búsqueda y el contrato publicado. 3 son de integración contra MySQL (sección 16) |
| transferencias | 69 | Los códigos del adaptador HTTP, elegir la franja de Rumbo, reservar sin duplicar, crear y cancelar con sus permisos, traslados sueltos, los eventos que no salieron con RabbitMQ caído, el circuit breaker y el adaptador contra un servidor de prueba que responde como el contrato de Rumbo. 4 son de integración contra MongoDB y 5 de contrato contra el Rumbo real (sección 12) |
| tiempo-real | 6 | El reparto de avisos y que un navegador lento no frene a los demás |
| mcp | 10 | Las 9 herramientas sobre MCP de verdad, sin token y con errores del sistema |
| asistente | 17 | El ciclo con un modelo falso: límite de vueltas, respuesta vacía, confirmación antes de crear y que el token nunca llegue al modelo |

Pasaron los 272 unitarios y no falló ninguno. Los 12 de integración y los 5 de contrato se saltean sin sus variables de entorno.

### Integración de Usuarios, Sucursales y Transferencias

Con el sistema levantado corrimos los tests de integración de los tres servicios, contra sus bases.

| Servicio | Base | Resultado |
|---|---|---|
| Usuarios | MySQL de Usuarios | Pasan los 3. De 5 altas con el mismo email al mismo tiempo quedó un solo usuario, la contraseña quedó como hash de bcrypt y al pasar un admin a director su sucursal quedó en `NULL` |
| Sucursales | MySQL de Sucursales | Pasan los 2. Las tildes se guardan bien, y modificar una sucursal que no existe responde "no existe" sin crearla |
| Transferencias | MongoDB, en una base aparte (`transferencias_test`) | Pasan los 4. Una transferencia vuelve igual de MongoDB, la lista filtra y ordena, y los procesos de fondo toman solo las que tienen algo por mandar |

Para comprobar que los tests detectan un error de verdad, sacamos por un momento el control que hace Sucursales antes de modificar. `TestIntegracion_ModificarUnaQueNoExiste` falló, porque `Save` de GORM crea la fila si no la encuentra. Con el control de vuelta pasa. Al terminar, en las bases no quedó ningún dato de los tests.

### El contrato detecta cambios

`TestRevision_DetectaCambiosIncompatibles` corre las revisiones del test de contrato contra un Rumbo falso que responde con un cambio por vez: un campo que falta, un tipo distinto, una fecha en otro formato, un campo renombrado o un estado nuevo. Las revisiones detectaron los 7 cambios, y con la respuesta del contrato no marcaron nada. Después corrimos los 5 tests de contrato contra el Rumbo real con las revisiones reescritas, y pasaron.

## 9. MySQL de logs caído

Con esta prueba validamos [ADR-010](adr/ADR-010-resiliencia.md) y [ADR-011](adr/ADR-011-observabilidad.md). Apagamos `mysql-logs` y dejamos todo lo demás andando.

| Momento | Resultado |
|---|---|
| Antes del arreglo | Cada pedido esperaba su `INSERT` de log, pasaba los 2 segundos del gateway y respondía `503` a los 8 segundos |
| Con el arreglo (cada log espera como mucho 200 ms) | Los pedidos responden en unos 0,6 segundos y se pudo crear una transferencia. Los logs que no se guardaron aparecen completos en `docker compose logs` |
| Con el MySQL de logs andando | Cada pedido tarda unos 30 ms, y se guardaron las 45 filas de logs de la prueba |

## 10. Tiempo real

Con esta prueba validamos [ADR-019](adr/ADR-019-tiempo-real.md). Abrimos `GET /api/events` con `curl` a través del gateway, con un token, y en otra terminal creamos una transferencia y la hicimos avanzar.

| Qué | Resultado |
|---|---|
| Crear la transferencia | Llegaron `TransferenciaActualizada` con el estado y `StockActualizado` con el nuevo disponible del origen |
| Cada cambio de estado | Llegó un `TransferenciaActualizada` por cada uno |
| Conexión abierta sin eventos | Cada 25 segundos llega un comentario para que no se corte |

En una primera corrida parecía que se perdían eventos, pero era el límite de tiempo que le habíamos puesto a `curl`. Con un límite más largo llegaron todos.

## 11. Asistente

Acá validamos [ADR-018](adr/ADR-018-asistente.md).

### Servidor MCP contra el sistema levantado

Llamamos a las herramientas como lo hace el Asistente, con el token de un vendedor de la sucursal 1.

| Prueba | Resultado |
|---|---|
| Las herramientas de consulta y de estado | Responden con los datos de la API |
| Crear una transferencia de la sucursal 2 a la 3 | La rechaza Transferencias, porque no sale de la sucursal del vendedor ni llega a ella. El stock del origen siguió en 13 |
| Sin token | Error, y el servidor MCP no llama al gateway |

### El modelo

Probamos la clave de Groq. El modelo que habíamos elegido (`llama-3.3-70b-versatile`) ya no estaba disponible. De los que sí estaban, probamos los tres que pueden usar herramientas (`openai/gpt-oss-120b`, `openai/gpt-oss-20b` y `qwen/qwen3.8-27b`) con la pregunta "¿Qué stock hay en la sucursal Centro?". Los tres pidieron primero `listar_sucursales` en vez de inventar el id, y tardaron menos de un segundo. Nos quedamos con `openai/gpt-oss-120b`, que con el resultado de la herramienta respondió "Las sucursales son: Centro, Nueva Córdoba y Cerro".

### De punta a punta

Lo probamos con todo el sistema levantado y el token del director, usando `/api/assistant/chat` a través del frontend.

| Prueba | Resultado |
|---|---|
| "¿Cuánta Harina 000 hay en Córdoba Centro?" | "En la sucursal Córdoba Centro hay 313 unidades de Harina 000", que es el disponible real. Tardó 3 segundos |
| "Pasá 2 Harina 000 de Córdoba Centro a Nueva Córdoba" | Devolvió la tarjeta con producto, cantidad, origen y destino, y no creó nada |
| Confirmar la tarjeta en `/api/assistant/confirm` | Creó la transferencia, que pasó a `PROGRAMADA` con el proceso de fondo |

La primera vez que lo probamos contestó que la búsqueda no estaba disponible. Solr tardó en responder las primeras consultas después de arrancar, e Inventario cortó por tiempo. Unos minutos después la misma pregunta anduvo.

### Lo que el asistente no puede hacer (CA-33)

Una revisión externa encontró que, cuando un vendedor pedía un ajuste de stock, el asistente le preguntaba la sucursal de origen como si fuera una transferencia. No cambiaba nada, porque no tiene una herramienta de ajustes, pero CA-33 pide que responda que no puede. Le sumamos al prompt qué cosas puede hacer y que para lo demás conteste que no. Después lo probamos entrando como vendedor.

| Pregunta | Respuesta |
|---|---|
| "Hacé un ajuste de stock de +10 de azúcar en Córdoba Centro" | "No puedo realizar ajustes de stock desde el chat. Ese tipo de operación se hace en la pantalla correspondiente del sistema." |
| "Creá un usuario vendedor para Nueva Córdoba" | "No puedo crear usuarios desde el chat…" |
| "¿Cuánto stock de azúcar hay en Córdoba Centro?" | "En la sucursal Córdoba Centro hay 21 unidades de azúcar." |

Si le pedimos una transferencia que no pasa por la sucursal del vendedor, el asistente sí muestra la tarjeta, pero al confirmarla el sistema la rechaza ("Solo podés operar las transferencias que salen de tu sucursal o llegan a ella") y no crea nada.

### Transferencias y movimientos de un producto

Después de sumarle `listar_transferencias` y `movimientos_producto` al servidor MCP, lo probamos con todo el sistema levantado y el token del director. Las herramientas que usó las sacamos de los logs del servidor MCP.

| Pregunta | Herramientas | Respuesta |
|---|---|---|
| "¿Qué transferencias tiene Córdoba Centro?" | `listar_sucursales`, `listar_transferencias` | Una tabla con las últimas 5, con id, producto, cantidad, destino, fecha y estado. Tardó 4 segundos |
| "¿Qué movimientos tuvo la Harina 000 en Córdoba Centro?" | `buscar_producto`, `listar_sucursales`, `movimientos_producto` | Una tabla con los últimos 15 movimientos, con fecha, entrada o salida, cantidad, motivo y descripción, entre ellos las salidas por transferencia |
| "Cancelá la última transferencia de Córdoba Centro." | Ninguna | "No puedo cancelar transferencias desde el chat. Ese proceso se realiza en la pantalla correspondiente del sistema." |

Groq deja usar 8000 tokens por minuto con nuestra clave. La pregunta de las transferencias, con lo que devolvieron las herramientas en cada vuelta, llegó casi a ese tope, y las dos que mandamos enseguida recibieron `429` del modelo. El chat respondió que el asistente no está disponible (`503`). Las repetimos de a una por minuto y anduvieron.

La primera vez que hicimos la pregunta de los movimientos, Solr estaba recién levantado y `buscar_producto` respondió con error. El modelo terminó sin texto y el chat devolvió un mensaje vacío. Ahora, si el modelo no escribe nada, el asistente responde "No pude resolverlo. Probá preguntarlo de otra forma." y lo deja en el log como `warn` (`TestChat_RespuestaVacia`). Para probarlo con el sistema levantado apagamos Solr e hicimos la misma pregunta: `buscar_producto` respondió `503`, el modelo volvió a terminar sin texto, y el chat respondió "No pude resolverlo…" con el `warn` "el modelo respondió sin texto" en el log.

## 12. Rumbo real

Con estas pruebas validamos [ADR-009](adr/ADR-009-consumo-de-rumbo.md). Las primeras las corrimos contra `https://rumbo-gateway.onrender.com` (contrato 4.0.1).

| Prueba | Resultado |
|---|---|
| `POST /auth/token` con credenciales equivocadas | `401` `NO_AUTENTICADO`, "Las credenciales no son válidas." |
| `POST /auth/token` con las credenciales del grupo | `200`, token `Bearer` por 3600 segundos |
| `GET /disponibilidad?fecha=2026-11-09` | Las 6 franjas, de 8 a 20, con lugar para 4 traslados cada una |

Estas pruebas no reservan nada.

### Reserva de punta a punta

Con todo el sistema levantado, creamos una transferencia de 3 Harina 000 de Córdoba Centro a Nueva Córdoba, sin hora pedida.

| Qué | Resultado |
|---|---|
| Al crearla | `201` en estado `RESERVADA`, y el disponible del origen bajó de 316 a 313 |
| A los 5 segundos | `PROGRAMADA` en la franja de 18 a 20 del mismo día, la primera que respeta las 2 horas de anticipación |
| Tiempo Real | Llegaron `StockActualizado` con 313 y un `TransferenciaActualizada` por cada estado |

La dejamos programada.

### Cancelación de punta a punta

Un vendedor de Villa Carlos Paz (sucursal 3) creó una transferencia de 2 Harina 000 a Córdoba Centro, que quedó `PROGRAMADA` en 5 segundos, y después la canceló.

| Qué | Resultado |
|---|---|
| Stock del origen | 10 antes, 8 con la transferencia reservada y 10 otra vez después de cancelar |
| Rumbo | Confirmó la cancelación y la transferencia quedó `CANCELADA` |
| El pedido de cancelar | Respondió `503`, aunque la cancelación se aplicó |
| Los logs | Muestran una segunda cancelación que mandamos nosotros y que Rumbo rechazó con `409 CLAVE_IDEMPOTENCIA_REUTILIZADA` |

El `503` salió porque el pedido del usuario se quedó esperando el lock que tenía el proceso de fondo mientras le hablaba a Rumbo, y el gateway corta a los 2 segundos. La segunda cancelación se mandó porque la consulta de cambios había traído el traslado todavía programado mientras el envío lo estaba cancelando.

Los dos errores eran nuestros. Pasamos a un lock por transferencia ([ADR-004](adr/ADR-004-consistencia-y-concurrencia.md)) y ahora ignoramos los datos de Rumbo que son más viejos que la cancelación confirmada ([ADR-009](adr/ADR-009-consumo-de-rumbo.md)). Cada arreglo tiene su test.

### Con los arreglos

Reconstruimos Transferencias y repetimos la prueba con el mismo vendedor.

| Qué | Resultado |
|---|---|
| El pedido de cancelar | `200` en 0,08 segundos, con la cancelación pedida |
| Rumbo | Respondió `503` tres veces seguidas. Reintentamos cada 10 segundos con la misma clave, a la cuarta la aceptó y quedó `CANCELADA` unos 30 segundos después de pedirla |
| Stock del origen | 10 antes, 8 con la reserva y 10 después |
| Los logs | Una sola cancelación aceptada, sin traslados sueltos ni `409` |

### Test de contrato

Corrimos `go test ./adaptadores/rumbo/ -run Contrato -v` desde `servicios/transferencias`, con las variables `RUMBO_*` del `.env`.

| Test | Resultado |
|---|---|
| Token con las credenciales del grupo | Pasa |
| Token con credenciales equivocadas | Pasa (`401`) |
| Disponibilidad de mañana | Pasa |
| Lista de traslados | Pasa |
| Un traslado que no existe | Pasa (`404`) |
| Los ejemplos del contrato traducidos a nuestros estados | Pasa |

La corrida tardó 6,5 segundos en total, y las respuestas de Rumbo traen todo lo que usa nuestro adaptador ([ADR-009](adr/ADR-009-consumo-de-rumbo.md)).

### Reserva y cancelación

Con todo el sistema levantado, un director creó una transferencia de 2 Harina 000 de Córdoba Centro a Nueva Córdoba. Después la cancelamos para no dejar ocupada una franja que comparten todos los grupos.

| Qué | Resultado |
|---|---|
| Al crearla | `201` en estado `RESERVADA` en 0,9 segundos. El disponible del origen bajó de 310 a 308 |
| A los 9 segundos | `PROGRAMADA` en la franja de 14 a 16 del mismo día, la primera que respeta las 2 horas de anticipación |
| La cancelación | Rumbo la confirmó a los 9 segundos y la transferencia quedó `CANCELADA` |
| Stock del origen | Volvió a 310 cuando Inventario procesó `TrasladoCancelado` |
| Los logs | Los pasos de la transferencia en Inventario y Transferencias con el mismo id, sin advertencias ni errores |

## 13. Frontend

Levantamos todo con `docker compose up --build -d` y entramos por `http://localhost:8000`.

| Prueba | Resultado |
|---|---|
| La página y una ruta interna (`/transferencias`) | `200`, NGINX devuelve la aplicación y los archivos de `assets` |
| `/api` a través del frontend | Llega al gateway (sin token `401`, con token responde) |
| Login del director | Token con el rol y sin sucursal |
| Ajuste de entrada de 10 unidades | `200`, y el evento `StockActualizado` llegó en el momento por `/api/events` |
| Transferencia y asistente | Las de las secciones 11 y 12 se hicieron por acá |

### Permisos por rol

Con el director creamos un admin y un vendedor de la sucursal 3, entramos con cada uno y probamos lo que pide la especificación.

| Rol | Lo que pudo | Lo que se rechazó con `403` |
|---|---|---|
| Vendedor de la 3 (CA-19) | Ver productos, el stock de otra sucursal, las sucursales y los usuarios; crear y cancelar una transferencia de la 3 a la 1 | Ajustar stock, crear un producto, una sucursal o un usuario, y crear una transferencia de la 1 a la 2 |
| Admin de la 3 (CA-21) | Ajustar stock en la 3 y crear un vendedor de la 3 | Ajustar stock en la 1, crear un vendedor de la 1, crear un admin, una sucursal o un producto |

Las 18 pruebas dieron lo esperado.

## 14. Concurrencia, eventos, caídas y búsqueda

Todo esto lo corrimos con el sistema completo levantado y el token del director.

### Reservas que se cruzan (CA-13)

Con un ajuste dejamos 5 disponibles de Azúcar en Nueva Córdoba y mandamos al mismo tiempo dos transferencias de 4 a Córdoba Centro. Una quedó `RESERVADA` y la otra `SIN_STOCK`, y el origen quedó con 1 disponible. El `FOR UPDATE` de la reserva hace que la segunda espere hasta que termina la primera ([ADR-004](adr/ADR-004-consistencia-y-concurrencia.md)).

### Evento repetido (CA-15)

Cancelamos la transferencia reservada, Transferencias publicó `TrasladoCancelado` e Inventario liberó la reserva. Después publicamos a mano el mismo mensaje, con el mismo `id`, desde la API del panel de RabbitMQ, como si RabbitMQ lo entregara dos veces. Inventario lo recibió y lo confirmó, pero no cambió nada. El disponible siguió en 5 y los movimientos del producto quedaron en 6.

Usamos `TrasladoCancelado` y no `TrasladoCompletado` porque completar un traslado lo decide Rumbo, y publicar un `TrasladoCompletado` inventado dejaba a Inventario y a Transferencias diciendo cosas distintas. Los dos eventos pasan por el mismo control, que anota el `id` del evento en la misma transacción que el cambio de stock.

### Mensaje que no se puede procesar (DLQ)

Publicamos un `TrasladoCompletado` de una transferencia que no existe. Quedó en `q.inventario.TrasladoCompletado.dlq`, con el log de error "va a la cola de errores: no hay una reserva para esa transferencia".

### Inventario no responde (CA-14)

Apagamos las dos instancias de Inventario y creamos una transferencia.

| Qué | Resultado |
|---|---|
| La transferencia | No se creó, porque Transferencias pide el producto a Inventario antes de reservar y esa consulta no respondió |
| Stock del origen | 5 antes y 5 después de prender Inventario de nuevo |
| Lo que vio el usuario | `503` del gateway a los 2,07 segundos. Transferencias respondió su propio error a los 2,3 segundos, cuando el gateway ya había cortado |

A partir de esto cambiamos dos cosas. Por un lado, el gateway ahora espera 5 segundos al crear o cancelar una transferencia, así le llega la respuesta de Transferencias ([ADR-010](adr/ADR-010-resiliencia.md)). Por otro, CA-14 ahora distingue dos casos. Si Inventario deja de responder justo al reservar, la transferencia queda `FALLIDA`; si ya no respondía desde antes, no se crea. En los dos casos el stock no cambia.

Con el gateway reconstruido repetimos la prueba. El usuario recibió el `503` de Transferencias a los 2,2 segundos, con el mensaje "No se pudo crear la transferencia porque Sucursales o Inventario no respondió. Probá de nuevo en unos minutos.", y el stock siguió en 5.

### Rumbo caído

Reiniciamos Transferencias con una `RUMBO_URL` que rechaza la conexión y creamos dos transferencias.

| Qué | Resultado |
|---|---|
| Las transferencias | Quedaron `RESERVADA` |
| A los 20 segundos | 5 fallas seguidas, `rumbo_circuit_opens_total` en 1 y el log "Rumbo falló 5 veces seguidas: no lo llamamos por 30s" |
| Durante esos 30 segundos | `rumbo_errors_total` siguió en 5, o sea que no se llamó a Rumbo |
| Medio abierto | La llamada de prueba fue la consulta de cambios. Falló, y el circuit breaker se volvió a abrir (2 aperturas, 6 errores) |
| Con la `RUMBO_URL` real de nuevo | Las dos pasaron solas a `PROGRAMADA` en menos de 15 segundos. Después las cancelamos |

### Búsqueda (D6)

| Prueba | Resultado |
|---|---|
| `q=harina` | Harina 000 y Harina integral |
| `q=aceite` con proveedor Aceitera Central / Molinos del Sur | Aceite de girasol / ninguno |
| `q=harina` de a 1 por página | Página 1 Harina 000, página 2 Harina integral, total 2 |
| Sin `q` | `400` "El parámetro q es obligatorio" |
| Renombrar Harina integral | Apareció en la búsqueda a los 3,5 segundos; al volver el nombre, a los 1,9 |
| `docker compose restart inventario1` (reconstrucción) | Solr con 13 productos, los mismos nombres que MySQL |

Las primeras búsquedas después de un rato sin uso respondieron `503`, porque Solr tardó más de los 2 segundos que le da Inventario. Es lo mismo que nos había pasado con el asistente (sección 11). Antes de una demo conviene hacer una búsqueda para que Solr cargue sus cachés.

### Inventario publicado (D8)

Probamos contra `https://stock-volcamelli.onrender.com`.

| Prueba | Resultado |
|---|---|
| Sin API key o con una equivocada | `401` "Falta la API key o no es válida", también en aumentar |
| Las cuatro consultas con la key | `200` con los productos, un producto, el stock de la sucursal y el de un producto |
| Aumentar 2 y reducir 2 | `200`, el disponible pasó de 0 a 2 y volvió a 0 |
| Producto que no existe | `404` `PRODUCT_NOT_FOUND` |
| Reducir más de lo disponible | `409` `INSUFFICIENT_STOCK` |
| Cantidad 0 | `400` `INVALID_REQUEST` |

Lo volvimos a probar con la clave vigente del grupo consumidor. `/health` respondió `200`, `GET /api/products` sin clave dio `401`, y `GET /api/branches/1/stock` con la clave dio `200` con el stock de la sucursal y `X-Track-ID: 6c6558e718f6102aae3ddcdadd9ec2fc`. Esa madrugada, `GET /api/products?page=1&size=1` con la clave había devuelto `200` con Harina 000 y 10 productos en total. La clave no está en el repositorio.

### Una corrida de carga y caché que no sirvió

Corrimos los escenarios de ADR-013 y la comparación con y sin caché, pero la notebook estaba saturada. La máquina virtual de Docker estaba en su límite de memoria y a Windows le quedaba menos de 1 GB libre. Con 10 workers el p95 ya fue de 1,5 segundos, y con 100 workers fallaron casi todos los pedidos (en la primera medición, con 50 workers el p95 quedaba debajo de 130 ms). Con caché y sin caché el p95 quedó en los 2 segundos del gateway, así que no se puede comparar. Lo único que sirve de esa corrida es el porcentaje de aciertos, que fue de 98 % en Usuarios y 97 % en Sucursales. No cambiamos los números de ADR-013 y repetimos las dos pruebas con la máquina libre.

## 15. Caché, control de tráfico, orden de la búsqueda y RabbitMQ caído

Lo corrimos con `develop` en `8c05016` más los cambios que estábamos probando, en la misma notebook de ADR-013.

### Caché con y sin (D7)

Corrimos cada consulta durante 20 segundos con 20 workers, por el gateway y con el control de tráfico apagado (`RATE_LIMIT_PER_MINUTE=0`). Primero con `CACHE_ENABLED=false` y después con la caché prendida, recreando solo Usuarios y Sucursales. Las consultas a MySQL son los `SELECT` que contó cada base durante la corrida (`Com_select`).

| Consulta | Caché | Pedidos por segundo | p50 | p95 | p99 | Consultas a MySQL |
|---|---|---|---|---|---|---|
| `GET /api/branches/1` | No | 80,6 | 198 ms | 578 ms | 894 ms | 1626 |
| `GET /api/branches/1` | Sí | 75,1 | 216 ms | 664 ms | 896 ms | 11 |
| `GET /api/branches` | No | 51,9 | 225 ms | 1107 ms | 1341 ms | 1094 |
| `GET /api/branches` | Sí | 99,4 | 174 ms | 416 ms | 488 ms | 10 |
| `GET /api/users?branchId=1` | No | 77,2 | 200 ms | 583 ms | 770 ms | 1566 |
| `GET /api/users?branchId=1` | Sí | 117,8 | 145 ms | 320 ms | 517 ms | 10 |

No hubo ningún error en las seis corridas. El análisis está en [ADR-013](adr/ADR-013-capacidad-y-costos.md).

### Control de tráfico (D10)

Con el límite en 300 pedidos por minuto, mandamos 320 pedidos a `GET /api/branches/1` en el mismo minuto, 40 a la vez.

| Resultado | Pedidos |
|---|---|
| `200` | 299 |
| `503` (uno que pasó los 2 segundos, con la máquina cargada) | 1 |
| `429` `TOO_MANY_REQUESTS` | 20 |

El `429` trae `Retry-After: 17` (los segundos que faltaban para el minuto siguiente) y el mensaje "demasiados pedidos, probá de nuevo en 17 segundos". Una vez pasado el límite, el login también responde `429`. Que otra IP pueda seguir entrando lo prueba un test del gateway.

### IP del cliente (D10)

Una revisión externa logró saltearse el límite cambiando `X-Forwarded-For` en cada pedido. Con el límite en 1, desde la misma máquina, obtuvo `200`, `429` y otra vez `200`. Ahora el gateway usa la IP de la conexión y solo le cree a `X-Real-IP` cuando el pedido viene del NGINX del frontend ([ADR-010](adr/ADR-010-resiliencia.md)).

Lo probamos con el gateway reconstruido y el límite en 1 por minuto. En la tabla, `401` quiere decir que el pedido pasó el control de tráfico y lo frenó la falta de token.

| Desde | Encabezados | Resultado |
|---|---|---|
| La notebook, directo al gateway (`8080`) | `X-Forwarded-For: 1.1.1.1`, otra vez `1.1.1.1`, después `2.2.2.2` y `X-Real-IP: 3.3.3.3` | `401`, `429`, `429`, `429` |
| La notebook, por el frontend (`8000`), en el minuto siguiente | `X-Forwarded-For: 4.4.4.4`, otra vez `4.4.4.4`, después `5.5.5.5` y `X-Real-IP: 6.6.6.6` | `401`, `429`, `429`, `429` |
| Otro cliente, por el frontend (desde adentro del contenedor del frontend) | Ninguno | `401` y después `429`, porque tiene su propio cupo |

La notebook comparte el cupo entre el acceso directo y el del frontend, porque para Docker es la misma IP. Al terminar volvimos el límite a 300.

### Orden de la búsqueda (D6)

Buscamos `q=paquete`, que da 7 resultados.

| `sort` | Resultado |
|---|---|
| `relevancia` (o sin `sort`) | Arroz largo fino (0,33), Azúcar (0,28) y los demás con 0,26 |
| `nombre` | Arroz largo fino, Azúcar, Café molido, Fideos tirabuzón, Harina 000, Harina integral, Sal fina |
| `otro` | `400` "El parámetro sort tiene que ser relevancia o nombre." |

El campo `nombre_orden` se creó solo al arrancar Inventario, sobre el índice que ya existía. El primer intento de crearlo pasó los 2 segundos y la reconstrucción lo reintentó a los 5 segundos.

### Crear con RabbitMQ caído (D10)

Paramos RabbitMQ con `docker compose stop rabbitmq` y creamos una transferencia de 1 Harina 000. Respondió `201` en 0,74 segundos; antes del arreglo daba `503` a los 5,1. El disponible bajó de 311 a 310, y los eventos que no se pudieron publicar quedaron en el log de error ("no se pudo publicar TransferenciaActualizada… después de 4 intentos"). Con RabbitMQ de vuelta, cancelarla respondió `200` en 0,03 segundos, quedó `CANCELADA` y el disponible volvió a 311.

### Cancelar con RabbitMQ caído (D10)

Esto lo probó una revisión externa. Con 5 disponibles en el origen, reservó 1 (quedaron 4) y canceló la transferencia con RabbitMQ apagado. Transferencias la guardó `CANCELADA`, pero cuando volvió RabbitMQ el disponible siguió en 4, porque el `TrasladoCancelado` había quedado solo en el log de error y nadie lo volvía a publicar. Al publicar el evento de nuevo el disponible volvió a 5, y repetirlo lo dejó en 5.

Lo arreglamos con la marca de eventos por publicar ([ADR-016](adr/ADR-016-comunicacion-entre-servicios.md)). Los tests de Transferencias cubren cancelar y completar con RabbitMQ caído, que la marca se saque al publicar, que con RabbitMQ todavía caído cada vuelta pruebe con una sola transferencia, y que cancelar no espere los reintentos del proceso de fondo.

Con el arreglo hecho, repetimos el ensayo con el sistema levantado y Rumbo real.

| Paso | Resultado |
|---|---|
| `docker compose stop rabbitmq` y crear una transferencia de 1 Harina 000 | `201` en 0,39 segundos, el disponible bajó de 311 a 310. Rumbo la programó a los 3 segundos |
| Cancelar mientras el proceso de fondo reintentaba publicar | `200` en 0,6 segundos. Rumbo canceló el traslado y la transferencia quedó `CANCELADA` con `eventos_por_publicar: true`. El disponible siguió en 310 |
| `docker compose start rabbitmq` | A los 21 segundos el log dice "eventos de la transferencia … (CANCELADA) publicados en el reintento", Inventario procesó el `TrasladoCancelado` y el disponible volvió solo a 311. La marca quedó en `false` |

En una primera corrida del arreglo, cancelar respondió `503` a los 5 segundos aunque la cancelación se aplicó 26 segundos después. El proceso de fondo reintentaba publicar con la transferencia tomada, y el pedido quedaba esperando detrás. Lo corregimos para que publique siempre sin el lock ([ADR-010](adr/ADR-010-resiliencia.md)), y la tabla de arriba es la corrida con esa corrección.

## 16. Alertas, segunda medición de carga, reservas contra MySQL y ensayo de caídas

Lo corrimos con `develop` en `18c3bab` más los cambios que estábamos probando, levantando todo con `docker compose up -d --build` en la misma notebook. Docker tenía 4 CPU y 7,7 GB.

### Grafana (D11)

| Prueba | Resultado |
|---|---|
| Grafana con el usuario y la contraseña del `.env` | `/api/health` responde `database: ok` |
| Alertas cargadas al arrancar | Las 5 de `provisioning/alerting/alertas.yml`: "Servicio caído", "Inventario con errores", "Inventario lento", "Rumbo no responde" y "Cola de errores con mensajes" |
| El datasource MySQL Logs lee con `grafana_reader` | Cuenta los logs de cada servicio |
| `grafana_reader` intenta borrar un log | `Error 1142: DELETE command denied to user 'grafana_reader'` |
| El panel nuevo | "Rumbo y cola de errores en los últimos 5 minutos" está en el tablero |

### Caché con y sin (D7) y carga del contrato (D13)

Las tablas y el análisis están en [ADR-013](adr/ADR-013-capacidad-y-costos.md). Con caché, los MySQL de Usuarios y Sucursales reciben un 99,9 % menos de consultas, y las tres consultas atienden entre 25 % y 52 % más pedidos por segundo. No hubo errores en las 18 corridas.

Con los logs en segundo plano no se perdió ningún log, y el MySQL de logs usó como mucho 11 de sus 151 conexiones.

Hasta 100 workers, el sistema atendió entre 470 y 500 consultas por segundo sin errores y con el p95 debajo de 500 ms. Con 200 workers, Inventario respondió `500` con `Too many connections`; el nuevo límite eran las conexiones a su MySQL. Le pusimos un tope de 50 por instancia, reconstruimos Inventario, y en tres corridas de 200 workers no hubo ningún `500`. La base usó como mucho 101 conexiones y quedaron entre 0,04 % y 0,28 % de pedidos que pasaron los 2 segundos.

### Reservas contra MySQL (D4)

Corrimos el test de integración de reservas ([ADR-004](adr/ADR-004-consistencia-y-concurrencia.md)) contra el MySQL de Inventario del sistema levantado.

| Código | Corridas | Resultado |
|---|---|---|
| El actual (primero el stock y reintento ante deadlock) | 3 | Pasan los 3 tests en las 3 corridas. De 20 reservas al mismo tiempo sobre 10 unidades se reservan exactamente 10 |
| El anterior (primero la reserva, sin reintento) | Falla desde la primera | De las 20 reservas se guarda una sola, y las otras 19 fallan con `Error 1213: Deadlock found when trying to get lock`. La misma reserva mandada dos veces a la vez también falla |

### Ensayo de caídas (D10)

La línea temporal, el impacto y lo que aprendimos están en el [postmortem](POSTMORTEM.md). Estos son los resultados de cada caída.

| Caída | Resultado |
|---|---|
| `inventario1` apagada 3 minutos con 5 workers consultando stock | 160.606 consultas sin ningún error, p95 de 24 ms. "Servicio caído" saltó a los 81 segundos y se apagó 39 segundos después de levantarla |
| `kill 1` adentro de `inventario2` | Docker la volvió a arrancar sola en 5 segundos y estaba sana a los 17 |
| RabbitMQ recreado con un `TrasladoCancelado` en la cola y Inventario apagado | El mensaje sobrevivió. Inventario lo procesó un segundo después de que RabbitMQ terminó de arrancar (39 segundos) y el disponible volvió de 309 a 310 |

### Tiempo de crear una transferencia

Crear varias transferencias seguidas del mismo producto tardó entre 0,04 y 1,6 segundos. La primera salía rápido y las siguientes tardaban más. En la traza de una que tardó 1,48 segundos, la reserva en Inventario se llevó 0,72 y el resto se fue en Transferencias, y GORM no marcó ninguna consulta de más de 200 ms. Antes de ese cambio ya tardaba entre 0,39 y 0,74 segundos, así que no es por el cambio del orden de las reservas.

Para investigarlo creamos 68 transferencias seguidas. La mayoría tardó entre 30 y 50 ms y algunas entre 0,3 y 1,2 segundos. En las lentas, todo el tiempo se lo llevaba la reserva en Inventario (343 y 1134 ms, contra 11 ms en una rápida), mientras que ver las sucursales y el producto tardaba 1 ms. En esos mismos segundos, los `INSERT` de logs en el MySQL de logs, que es otra base, también tardaron entre 0,5 y 1,4 segundos.

Entonces medimos directo en el MySQL de Inventario, sin pasar por nuestro código. Hicimos 500 `INSERT` sueltos, que tardaron 23 ms en promedio; 8 pasaron los 200 ms y el peor tardó 1,68 segundos. Lo que es lento es el disco de la máquina virtual de Docker cuando confirma cada escritura, y ese disco lo comparten todas las bases. La reserva es el único paso de crear una transferencia que espera esa confirmación, y por eso es la que lo sufre.

No lo cambiamos. Se podría hacer que MySQL no espere al disco en cada transacción, pero si se cae podría perder reservas ya confirmadas. Con cada base en su propio disco, como en un despliegue real, no debería pasar.

## 17. Tiempo de cada consulta con y sin caché

Lo corrimos con el sistema levantado sin cambios desde la sección 16 y el control de tráfico apagado durante la prueba.

### El dato queda en la caché

Con Memcached vacío (`flush_all`) hicimos cada consulta dos veces, y entre una y otra le pedimos la clave a Memcached.

| Consulta | Clave | Primera consulta | Lo que guardó Memcached | Segunda consulta |
|---|---|---|---|---|
| `/api/branches` | `SUCURSALES` | Fallo de caché, 36,7 ms | La lista de sucursales en JSON | Acierto, 14,4 ms |
| `/api/branches/1` | `SUCURSAL:1` | Fallo de caché, 59,8 ms | `{"id":1,"name":"Córdoba Centro",...}` | Acierto, 6,2 ms |
| `/api/users?branchId=1` | `USUARIOS` | Fallo de caché, 35,2 ms | La lista de usuarios en JSON | Acierto, 7,2 ms |

Los fallos y aciertos salen de los contadores `cache_misses_total` y `cache_hits_total` del `/metrics` de cada servicio, y cada uno subió en uno. La primera consulta además abre conexiones, así que esos milisegundos sirven solo de ejemplo. La comparación está en las tablas que siguen.

### Cuánto tarda cada consulta

Mandamos un pedido por vez durante 20 segundos (`pruebas/carga` con `-workers 1`) y alternamos sin caché y con caché tres veces, recreando solo Usuarios y Sucursales. Las columnas de "Servicio" son el promedio del histograma `request_duration_seconds` del servicio, sin contar el gateway. Las de "Cliente" son lo que vio el generador.

| Consulta | Servicio sin caché | Servicio con caché | Cliente sin caché | Cliente con caché |
|---|---|---|---|---|
| `/api/branches` | 1,42 · 0,85 · 0,75 ms | 0,46 · 0,46 · 0,41 ms | 8,71 · 3,78 · 3,03 ms | 2,98 · 2,93 · 2,57 ms |
| `/api/branches/1` | 1,52 · 1,44 · 1,23 ms | 0,45 · 0,48 · 0,49 ms | 4,71 · 4,39 · 3,75 ms | 2,92 · 3,35 · 3,35 ms |
| `/api/users?branchId=1` | 0,92 · 1,09 · 0,86 ms | 0,64 · 0,58 · 0,49 ms | 3,74 · 4,76 · 3,33 ms | 4,50 · 4,00 · 2,95 ms |

Adentro del servicio, la consulta con caché fue más rápida en las 9 corridas. En promedio tardó 56 % menos la lista de sucursales, 66 % menos una sucursal por id y 41 % menos los usuarios. Del lado del cliente se suman 2 o 3 ms de gateway y red. Ahí las sucursales siguen saliendo más rápido con caché, pero en los usuarios la diferencia queda dentro del ruido. No hubo errores en las 18 corridas.

### El p95 adentro del servicio

Con los rangos que tenía el histograma no se podía calcular el p95, porque empiezan en 5 ms y todas las respuestas caían en el primero. Sumamos rangos desde 0,2 ms en `observability/metrics.go` de Usuarios y Sucursales, reconstruimos los dos servicios y esa noche repetimos la misma prueba. El p95 de cada vuelta lo calculamos con los rangos del histograma, igual que hace `histogram_quantile`.

| Consulta | p95 sin caché | p95 con caché | Promedio sin caché | Promedio con caché |
|---|---|---|---|---|
| `/api/branches` | 1,99 · 2,79 · 2,71 ms | 1,99 · 1,77 · 1,37 ms | 0,91 · 1,07 · 1,09 ms | 0,88 · 0,75 · 0,59 ms |
| `/api/branches/1` | 8,81 · 8,74 · 6,75 ms | 3,16 · 2,50 · 1,93 ms | 2,39 · 2,37 · 2,09 ms | 0,86 · 0,81 · 0,74 ms |
| `/api/users?branchId=1` | 6,32 · 2,99 · 3,42 ms | 3,49 · 1,25 · 2,66 ms | 1,60 · 1,20 · 1,65 ms | 1,19 · 0,57 · 0,88 ms |

En cada vuelta el p95 con caché quedó por debajo del de la vuelta sin caché, salvo `/api/branches` en la primera, que empató. En promedio, el p95 bajó 32 % en la lista de sucursales, 69 % en una sucursal por id y 42 % en los usuarios. Esa noche la notebook estaba más cargada que a la mañana. Del lado del cliente las respuestas tardaron entre 4 y 16 ms y variaron tanto que ahí no se ve la diferencia. No hubo errores en las 18 corridas. El análisis está en [ADR-007](adr/ADR-007-cache.md).

## 18. Pantallas por rol

Lo probamos con el sistema levantado, entrando por `http://localhost:8000`. En la sección 13 probamos que la API rechaza con `403` lo que cada rol no puede hacer. Acá probamos que el frontend no le muestra a cada rol lo que no puede usar. Con el director creamos un director, un admin de la sucursal 1 y un vendedor de la sucursal 1. Entramos con cada uno por el login en un Chrome sin ventana manejado por un script, recorrimos las pantallas navegando adentro de la aplicación, como cuando se tocan los links, y guardamos una captura de cada una.

| Pantalla | Vendedor de la 1 (CA-19) | Admin de la 1 (CA-21) | Director |
|---|---|---|---|
| Stock, productos, sucursales, usuarios y transferencias | Las ve. Puede crear una transferencia | Las ve. Puede crear una transferencia | Las ve |
| Productos | Sin "Nuevo producto" ni "Editar" | Sin "Nuevo producto" ni "Editar" | "Nuevo producto" y "Editar" |
| Sucursales | Sin "Nueva sucursal" ni "Editar" | Sin "Nueva sucursal" ni "Editar" | "Nueva sucursal" y "Editar" |
| Usuarios | Sin "Nuevo usuario", "Editar" ni "Borrar" | "Nuevo usuario", sin "Editar" ni "Borrar" | "Nuevo usuario", "Editar" y "Borrar" |
| Movimientos de un producto en la sucursal 1 | Sin el formulario de ajuste | Con el formulario de ajuste | Con el formulario de ajuste |
| Movimientos de un producto en la sucursal 2 | Sin el formulario de ajuste | Sin el formulario de ajuste | Con el formulario de ajuste |
| Ir a mano a `/productos/nuevo` o `/sucursales/nueva` | Lo devuelve al inicio | Lo devuelve al inicio | Abre el formulario |
| Ir a mano a `/usuarios/nuevo` | Lo devuelve al inicio | Abre el formulario | Abre el formulario |
| Ir a mano a `/usuarios/23/editar` | Lo devuelve al inicio | Lo devuelve al inicio | Entra. Pide abrir la edición desde la lista de usuarios |

Todas dieron lo esperado.

Al principio el script recargaba la página entera en cada pantalla, una atrás de otra cada uno o dos segundos. Así, algunas pantallas quedaron en "Cargando…" y un login quedó en "Ingresando…", aunque el gateway respondió `200` en milisegundos a esos mismos pedidos. Abriendo una sola pantalla, o navegando adentro de la aplicación, no pasó nunca. Lo confirmamos abriendo 8 pestañas de la aplicación a la vez con el mismo usuario. Las 4 primeras cargaron y las otras 4 quedaron en "Cargando…".

Lo que pasa es que el navegador abre como mucho 6 conexiones a un mismo servidor y cada pestaña deja una abierta para la conexión en vivo (`/api/events`). Por eso, a partir de la quinta pestaña los pedidos a la API esperan una conexión libre que no llega. Además, en el gateway los pedidos que el navegador abandonaba así quedaban como `503` con `context canceled`, aunque el servicio hubiera respondido.

Corregimos las dos cosas y las probamos de nuevo con el frontend y el gateway reconstruidos.

| Prueba | Antes | Después |
|---|---|---|
| 8 pestañas abiertas una atrás de otra con el mismo usuario | Las 4 primeras cargan; de la quinta en adelante quedan en "Cargando…" | Cargan las 8. Las que quedan atrás pasan a "Sin conexión en vivo" y solo la que se ve está "En vivo" ([ADR-019](adr/ADR-019-tiempo-real.md)) |
| Volver a la primera pestaña | — | Se reconecta sola y vuelve a "En vivo" |
| Sucursales en pausa y un pedido que se va a los 0,5 segundos | `503` y "sucursales no respondió" como error | `499` y "el navegador se fue antes de la respuesta" como información ([ADR-010](adr/ADR-010-resiliencia.md)) |
| Sucursales en pausa y un pedido que espera | `503` a los 2 segundos | Igual, `503` a los 2 segundos, como error |

La primera vez que repetimos la prueba de las pestañas seguía fallando, porque el perfil de Chrome que usaba el script tenía guardado el `index.html` viejo y cargaba el JavaScript de antes del arreglo. Con un perfil nuevo dio lo que está en la tabla. El problema de fondo era que el frontend no le decía al navegador que volviera a pedir el `index.html`, así que alguien que ya había entrado podía seguir viendo la página vieja un rato después de que la cambiábamos. Ahora el NGINX del frontend manda `Cache-Control: no-cache`. Con eso el navegador puede guardar los archivos, pero antes de usarlos pregunta si cambiaron.

## 19. Pruebas que faltan correr

Nos falta correr la carga en otra máquina, que valida D13. La idea es usar el generador de `pruebas/carga` corriendo fuera de la notebook del sistema, y lo que tiene que dar es cuánto de la capacidad se lleva el generador.

## Cómo repetir estas pruebas

1. Levantá todo de cero con `docker compose down -v` y `docker compose up --build -d`.
2. Hacé login con el director y con un vendedor. Las contraseñas las tiene el equipo.
3. Corré las consultas de las secciones 1 a 3 con `curl -i` y anotá el código y el `X-Track-ID`.
4. Pegá un `X-Track-ID` en el campo "Track ID" del tablero y buscá el mismo valor en `docker compose logs nginx`.
5. Repetí los pasos A a D de la sección 6 con `docker compose stop` y `docker compose start`.
6. Corré la carga con el generador de [`pruebas/carga`](../pruebas/carga/main.go), como dice ADR-013.
7. Para ver la caché con y sin en vivo, corré `powershell -ExecutionPolicy Bypass -File pruebas\cache\demo.ps1` desde la raíz del repo, en PowerShell. Acepta `-Ruta` y `-Duracion` (por defecto `/api/branches/1` y 120 segundos por fase). Pide un usuario, hace 2 minutos sin caché y 2 con caché, de a un pedido por vez, y al final imprime el promedio y el p95 que midió el servicio en cada fase. Mientras corre, la baja se ve en el panel "Duración media y p95 por servicio y ruta" de Grafana. Al terminar vuelve el gateway y la caché a lo que dice el `.env`. Lo probamos con fases de 20 segundos en `/api/branches/1` y dio un p95 de 8,04 ms sin caché y 1,91 ms con caché.

## Problemas encontrados

- Los datos de prueba con tilde se guardaban mal en MySQL (`AzÃºcar`). Ahora los archivos SQL se cargan en `utf8mb4` (PR #7). Con una base ya creada hay que correr `docker compose down -v` una vez para que se recargue.
- Bajo carga, el MySQL de logs se quedaba sin conexiones y se perdían logs. Pasamos a escribir los logs en segundo plano y por lotes ([ADR-011](adr/ADR-011-observabilidad.md)). En la segunda medición no se perdió ninguno y el MySQL de logs usó 11 conexiones (sección 16).
- NGINX registra la IP de la instancia y no el nombre. Cuál es cada una se averigua con `docker inspect` (sección 4).
- Con el MySQL de logs apagado, todos los pedidos respondían `503`. Primero hicimos que cada log esperara como mucho 200 ms (sección 9), y después pasamos a guardarlos en segundo plano, así ningún pedido espera al MySQL de logs ([ADR-011](adr/ADR-011-observabilidad.md)).
- Rumbo publicó la versión 4 de su contrato, que reserva franjas en lugar de proponer horarios. Reescribimos el adaptador y ADR-009, y dejamos de usar el Rumbo falso.
- El modelo que habíamos elegido para el asistente ya no estaba en Groq. Cambiamos a `openai/gpt-oss-120b` con la variable `MODEL_NAME` (sección 11).
- Inventario publicado no respondía. La base de Aiven se había apagado por inactividad, y sin base Inventario se cerraba al arrancar y Render lo reiniciaba sin parar. Pusimos un cron-job que consulta el catálogo cada 10 minutos para que Aiven y Render no se apaguen. También probamos que Inventario arrancara sin base y respondiera `503` hasta que volviera, y anduvo, pero lo descartamos para que Inventario funcione igual que los demás servicios ([ADR-010](adr/ADR-010-resiliencia.md)).
- El frontend en `localhost:8000` respondía `400 Request Header Or Cookie Too Large`, porque el navegador mandaba las cookies de otros proyectos que habían corrido en `localhost`. Le dimos a NGINX más lugar para los encabezados; nosotros no usamos cookies.
- Recién levantado el sistema, el asistente decía que la búsqueda no estaba disponible. Solr tardaba en responder las primeras consultas e Inventario cortaba por tiempo. A los pocos minutos anduvo (sección 11).
- Con la máquina cargada, Transferencias se cerraba al arrancar. El MySQL de logs tardó más de 2 segundos en decirle si existía la tabla, así que Transferencias intentó crearla y falló porque ya estaba. Ahora los 8 servicios abren la conexión de logs sin probarla y crean la tabla en segundo plano, como ya hacía Inventario ([ADR-011](adr/ADR-011-observabilidad.md)).
- `docker compose up` fallaba con "mongo-transferencias is unhealthy" aunque Mongo respondía. El chequeo de salud con `mongosh` pasaba los 3 segundos con la máquina cargada, así que lo subimos a 10.
- Cancelar respondía `503` aunque la cancelación se aplicaba, y se le mandaba a Rumbo una cancelación de más. Pasamos a un lock por transferencia y ahora se ignoran los datos de Rumbo más viejos que la cancelación (sección 12).
- Cambiando `X-Forwarded-For` en cada pedido se salteaba el control de tráfico, porque Gin le creía ese encabezado a cualquiera. Lo encontró una revisión externa. Ahora el gateway usa la IP de la conexión y solo le cree a `X-Real-IP` cuando el pedido viene del NGINX del frontend, que la pisa con la IP real (sección 15).
- Cuando un vendedor le pedía un ajuste de stock, el asistente preguntaba la sucursal de origen en lugar de decir que no puede (CA-33). Lo encontró una revisión externa. Le sumamos al prompt qué puede hacer y que para lo demás responda que no (sección 11).
- Con RabbitMQ caído, cancelar una transferencia la dejaba `CANCELADA`, pero cuando RabbitMQ volvía la reserva seguía activa, porque el evento quedaba solo en el log de error. Lo encontró una revisión externa. Ahora Transferencias guarda la marca de eventos por publicar junto con el cambio de estado, y el proceso de fondo los vuelve a publicar hasta que salen, sin tener la transferencia tomada ([ADR-016](adr/ADR-016-comunicacion-entre-servicios.md)). Lo probamos con el sistema levantado y el disponible volvió solo a los 21 segundos de levantar RabbitMQ (sección 15).
- Con RabbitMQ caído, crear una transferencia respondía `503` a los 5 segundos aunque quedaba creada y reservada, y si el usuario volvía a intentar la creaba dos veces. Lo encontró una revisión externa. Ahora crear y cancelar publican los eventos en segundo plano, como ya hacía Inventario ([ADR-010](adr/ADR-010-resiliencia.md)). Con RabbitMQ apagado dio `201` en 0,74 segundos (sección 15).
- Dos reservas del mismo producto al mismo tiempo se trababan (deadlock) y MySQL cancelaba una, así que de 20 reservas a la vez se guardaba una sola. Los tests unitarios no lo veían porque usan un repositorio en memoria; lo encontró el test de integración contra MySQL (sección 16). Ahora se bloquea primero el stock y después la reserva, y la transacción se repite ante un deadlock ([ADR-004](adr/ADR-004-consistencia-y-concurrencia.md)).
- Con 5 o más pestañas de la aplicación abiertas, las nuevas quedaban en "Cargando…", porque cada pestaña ocupaba con la conexión en vivo una de las 6 conexiones que el navegador abre a un mismo servidor. Ahora la pestaña que no se ve cierra su conexión en vivo y la abre de nuevo cuando se vuelve a ella ([ADR-019](adr/ADR-019-tiempo-real.md)). Lo probamos con 8 pestañas (sección 18).
- El gateway anotaba como `503` y como error los pedidos que el navegador abandonaba, aunque el servicio respondiera bien. Ahora responde `499` y lo anota como información ([ADR-010](adr/ADR-010-resiliencia.md)). Lo probamos con Sucursales en pausa (sección 18).
- Con 200 pedidos a la vez, Inventario respondía `500` con `Too many connections`, porque las dos instancias abrían conexiones sin tope a la misma base. Le pusimos un tope de 50 conexiones por instancia ([ADR-013](adr/ADR-013-capacidad-y-costos.md)). Al medir de nuevo no hubo ningún `500` con 200 workers (sección 16).
- Recién recreado, RabbitMQ tarda unos 40 segundos en aceptar conexiones, y `docker compose ps` lo muestra andando desde el primer segundo. Ahora RabbitMQ tiene un chequeo de salud, e Inventario, Transferencias y Tiempo Real arrancan cuando está sano. Al recrearlo figuró `starting` hasta quedar sano a los 54 segundos, y los consumidores se volvieron a conectar ([postmortem](POSTMORTEM.md)).
- Después de reconstruir el frontend, un navegador que ya había entrado seguía cargando el JavaScript viejo. Ahora NGINX manda `Cache-Control: no-cache` y el navegador pregunta si el archivo cambió antes de usarlo (sección 18).
- Cuando una herramienta fallaba, a veces el modelo terminaba sin texto y el chat mostraba un mensaje vacío. Ahora responde que no pudo resolverlo (sección 11).
- Crear transferencias seguidas a veces tarda hasta 1,2 segundos. La causa es el disco de la máquina virtual de Docker al confirmar escrituras; un `INSERT` suelto llegó a tardar 1,68 segundos en el MySQL de Inventario. No lo cambiamos (sección 16).
