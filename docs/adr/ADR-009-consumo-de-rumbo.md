# ADR-009 — Consumo de Rumbo (D9)

## Estado
Aceptado.

## Contexto
Para trasladar mercadería entre sucursales usamos Rumbo, el servicio de traslados de otro grupo. Consumimos su contrato 5.0.0 en `https://rumbo-gateway-fkqv.onrender.com`. Pedimos un token, consultamos qué franjas tienen lugar y reservamos una. Con `201 PENDIENTE` la franja ya está tomada. Rumbo pasa a `PROGRAMADO` cuando publica la reserva internamente. Para seguir el viaje consultamos los cambios en Rumbo.

Las franjas son de 2 horas entre las 8 y las 20, hora de Argentina. Se reservan con al menos 2 horas de anticipación y hasta 30 días adelante, y cada franja tiene un cupo de traslados que comparten todos los grupos que usan Rumbo.

Queremos que las transferencias se comporten como en la realidad, es decir que el usuario pueda elegir cuándo quiere que llegue la mercadería, seguir el viaje y cancelarlo. El stock pasa al destino recién cuando la mercadería llega.

## Decisión

### Qué usamos del contrato
| Operación de Rumbo | Para qué |
|---|---|
| `POST /auth/token` | Obtener el token. Dura 1 hora, así que lo guardamos en memoria y pedimos otro cuando está por vencer o si Rumbo responde `401` |
| `GET /disponibilidad?fecha=` | Ver qué franjas de un día tienen lugar |
| `POST /traslados` | Reservar el traslado en una franja |
| `GET /traslados?actualizado_desde=` | Consultar cada 60 segundos qué traslados cambiaron |
| `GET /traslados/{id}` | Ver un traslado puntual cuando Rumbo nos dice que su estado no permite lo que pedimos |
| `POST /traslados/{id}/cancelacion` | Cancelar una transferencia a pedido del usuario |

### Cómo elegimos la franja
Cuando el usuario crea la transferencia, además del producto, la cantidad y las sucursales, puede indicar dos cosas opcionales: a qué hora quiere que llegue y observaciones para el retiro o la entrega.

Si eligió una hora, reservamos la franja que la contiene, y si esa franja no tiene lugar, la primera que tenga lugar después. Si no eligió hora, reservamos la primera franja con lugar.

Para saber qué franjas tienen lugar consultamos la disponibilidad del día. Si ese día no queda ninguna, pasamos a la del día siguiente, y así hasta los 30 días que permite Rumbo. Si en esos 30 días no hay lugar, la transferencia queda `RECHAZADA` y se libera la reserva.

Elegimos la franja nosotros en lugar de mostrarle al usuario la lista de franjas para que la elija. De esta forma crear una transferencia sigue siendo un solo paso, igual que antes, y el usuario que no tiene apuro no tiene que pensar en horarios.

### Cómo pedimos el traslado
Le mandamos a Rumbo:

- `cosa`: el nombre del producto y la cantidad;
- `origen` y `destino`: el nombre y la dirección de cada sucursal, que traemos de Sucursales;
- `franja_inicio`: el inicio de la franja elegida, tal como lo devolvió la disponibilidad;
- `observaciones`, si las hay;
- `referencia_externa`: el id de nuestra transferencia.

Como `Idempotency-Key` usamos el id de la transferencia junto con el inicio de la franja. Antes de mandar el pedido guardamos la franja elegida, así un reintento usa la misma franja y la misma clave, y Rumbo no reserva dos veces aunque el primer pedido le haya llegado y no nos hayamos enterado. Si la franja ya no tiene lugar, la siguiente es otra franja y por eso lleva otra clave, como pide el contrato.

Al recibir `201 PENDIENTE` guardamos el id y la franja, y la transferencia pasa a `PROGRAMADA` en Stock Volcamelli. Con el id guardado, el proceso de fondo ya puede cancelar esa reserva y deja de enviar el POST de alta. Repetir el POST con la misma clave devuelve la respuesta original, por lo que consultamos los cambios vía GET.

### Cómo seguimos la transferencia
Cada 60 segundos consultamos los cambios desde la última fecha que procesamos y guardamos la nueva fecha. Cada traslado lo reconocemos por su `referencia_externa`. El adaptador de Rumbo traduce sus estados a los nuestros así:

| En Rumbo | Nuestro estado | Qué pasa con el stock |
|---|---|---|
| `PENDIENTE`, `PROGRAMADO` o `ASIGNADO` | `PROGRAMADA` | Sigue reservado. Mostramos la franja en la que llega |
| `EN_CURSO` | `EN_CURSO` | Sigue reservado. Si Rumbo informa una demora, la mostramos |
| `COMPLETADO` | `COMPLETADA` | Publicamos `TrasladoCompletado` e Inventario pasa el stock al destino |
| `CANCELADO` | `CANCELADA` | Publicamos `TrasladoCancelado` e Inventario libera la reserva |
| `NO_REALIZADO` o `INTERRUMPIDO` | `NO_REALIZADA` | Publicamos `TrasladoCancelado` e Inventario libera la reserva |

`ASIGNADO`, `NO_REALIZADO` e `INTERRUMPIDO` están en el contrato, pero esta versión de Rumbo no los produce. Los traducimos igual porque no cuesta nada, y así no tenemos que tocar el adaptador el día que empiecen a aparecer. `EN_CURSO` lo marca a mano un operador de Rumbo.

En cada consulta nos quedamos con el estado actual de cada traslado, aunque entre una consulta y otra haya pasado por varios. Por ejemplo, si el camión salió y llegó en el mismo minuto, pasamos de `PROGRAMADA` a `COMPLETADA` directamente. No perdemos nada importante, porque el stock solo se mueve en los estados finales, que son los últimos. Una transferencia nunca vuelve a un estado anterior, así que si llega un dato más viejo que el que ya tenemos, lo ignoramos.

Un traslado `INTERRUMPIDO` empezó pero no terminó. Suponemos que la mercadería vuelve al origen y por eso liberamos la reserva. Si se perdió algo en el camino, un ADMIN lo corrige con un ajuste.

Si Rumbo informa un estado que no está en esta tabla, lo dejamos registrado en los logs y la transferencia no cambia hasta que actualicemos el adaptador.

Si aparece un traslado de una transferencia que de nuestro lado ya terminó, lo cancelamos en Rumbo. Esto pasa cuando el usuario cancela mientras no sabíamos si el pedido le había llegado a Rumbo. En ese caso la cancelamos de nuestro lado y, si resulta que Rumbo sí lo había reservado, liberamos ese lugar de la franja para los demás grupos.

Antes de tomar un traslado como suelto miramos la fecha del dato. La consulta de cambios y el envío de las cancelaciones corren por separado, así que la consulta puede traer el traslado todavía `PROGRAMADO` justo cuando el envío ya lo estaba cancelando. Ese dato es más viejo que la cancelación confirmada y lo ignoramos. Por eso guardamos la fecha del último dato de Rumbo también cuando la transferencia ya terminó. Nos dimos cuenta probando contra el Rumbo real, porque mandábamos una segunda cancelación con la misma clave y otro motivo, y Rumbo la rechazaba con `409`.

### Cancelación
El usuario cancela desde nuestro frontend y escribe un motivo. Lo que hacemos depende del momento en que esté la transferencia:

| Momento | Qué hacemos | Nuestro estado |
|---|---|---|
| `RESERVADA`, todavía sin traslado en Rumbo | La cancelamos de nuestro lado, sin avisarle a Rumbo | `CANCELADA` |
| `PROGRAMADA` | Le mandamos la cancelación a Rumbo con el motivo. Rumbo la aplica en el momento | `CANCELADA` |
| `EN_CURSO` | No se puede cancelar | No cambia. El usuario ve que ya no se puede |

La cancelación a Rumbo se manda en segundo plano, y como `Idempotency-Key` usamos el id de la transferencia seguido de `-cancelacion`, para que no choque con la clave de la reserva. Hasta que Rumbo la confirma, la transferencia sigue `PROGRAMADA` y el usuario ve que la cancelación está pedida. Si Rumbo responde que el estado no lo permite, porque el traslado salió mientras tanto, consultamos el traslado y la transferencia sigue su estado actual.

Si la cancelación es con menos de 24 horas de anticipación, Rumbo la aplica igual y la marca como tardía para su operación. Nosotros no hacemos nada distinto.

### Errores de Rumbo
| Respuesta | Qué hacemos |
|---|---|
| `401` | Pedimos un token nuevo y reintentamos una vez |
| `409 SIN_DISPONIBILIDAD` | Otro grupo tomó el último lugar entre la consulta y la reserva. Buscamos la franja siguiente con lugar y la reservamos con otra clave |
| `422` porque la franja ya empezó o empieza en menos de 2 horas | Pasa si reintentamos tarde, por ejemplo después de que Rumbo estuvo caído. Rumbo no reservó nada, así que buscamos la siguiente franja con lugar |
| Otro `422` (datos inválidos o la carga excede la capacidad) | No reintentamos. La transferencia queda `RECHAZADA` con el motivo de Rumbo y se libera la reserva |
| `409` porque la clave ya se usó con otro pedido | Es un error nuestro, así que no reintentamos. La transferencia queda `RECHAZADA`, se libera la reserva y lo dejamos registrado en los logs para revisarlo |
| `409` porque el estado no permite la operación | Consultamos el traslado y actualizamos la transferencia según su estado actual |
| `429` | Esperamos los segundos que indica `Retry-After` |
| `502`, `503`, `504`, timeout o error de red | Reintentamos enseguida con la misma `Idempotency-Key`, hasta 3 intentos, esperando 1 segundo y después 2. Si los 3 fallan, el proceso de fondo vuelve a probar en su vuelta siguiente |

Si Rumbo devuelve un `codigo` que no conocemos, decidimos por el status, como pide su contrato. Un `4xx` es un problema del pedido y la transferencia queda `RECHAZADA`, y un `5xx` se reintenta.

Si a las 24 horas de creada la transferencia todavía no pudimos reservar, dejamos de intentar, la transferencia queda `RECHAZADA` y se libera la reserva. Si el pedido sí le había llegado a Rumbo aunque no nos enteramos, el traslado aparece en la consulta de cambios y lo cancelamos, como explicamos más arriba.

Cuántas veces reintentamos, cada cuánto y cuándo dejamos de llamar a Rumbo por un rato lo definimos en [ADR-010](ADR-010-resiliencia.md).

### Si Rumbo cambia o no está
Toda la traducción está en el adaptador de Rumbo ([ADR-002](ADR-002-arquitectura-interna.md)), así que si Rumbo cambia su contrato solo hay que tocar ese adaptador. Guardamos una copia de su contrato en el repositorio y lo probamos de dos formas:

- Los tests del adaptador (`rumbo_test.go`) levantan, dentro de cada test, un servidor que responde como dice esa copia. Así probamos cada caso (reserva, franja sin lugar, timeout, token vencido, reintentos, límite de pedidos) sin depender de que Rumbo esté andando. La contra es que si Rumbo cambia, estos tests siguen pasando.
- El test de contrato (`contrato_test.go`) le pregunta al Rumbo real y comprueba que sus respuestas todavía traen lo que el adaptador usa: el token con su vencimiento, las franjas con `inicio`, `fin` y `disponible`, la lista de traslados con los campos obligatorios y un estado que sabemos traducir, y el `404 NO_ENCONTRADA` de un traslado que no existe. Si Rumbo cambia algo de forma incompatible, falla. Solo hace consultas, así que no ocupa lugar en las franjas. Necesita las credenciales en variables de entorno, y si no las tiene se saltea. Para comprobar que de verdad detecta un cambio, `contrato_cambios_test.go` corre las mismas revisiones contra un Rumbo falso que responde con un cambio por vez (un campo que falta, un tipo distinto, un estado nuevo), y en todos los casos fallan ([TESTS.md](../TESTS.md)).

Si Rumbo está caído, el catálogo, el stock y las consultas que publicamos siguen funcionando. Las transferencias nuevas se crean igual y quedan `RESERVADA` hasta que Rumbo vuelve. Si el usuario cancela una transferencia `PROGRAMADA` mientras Rumbo está caído, guardamos la cancelación y se la mandamos cuando vuelve.

Rumbo corre en el plan gratis de Render y se duerme si nadie lo usa, por lo que el primer pedido puede tardar o devolver `502` o `504`. Por eso cada llamada reintenta. Antes, una falla así esperaba a la vuelta siguiente del proceso de fondo, aunque Rumbo ya estuviera despierto un segundo después.

Si Transferencias arranca sin la URL de Rumbo, no le manda nada y las transferencias quedan `RESERVADA`. Lo usamos en las pruebas de carga, para no ocupar el cupo de los otros grupos ([ADR-013](ADR-013-capacidad-y-costos.md)).

Transferencias corre en una sola instancia. Si hubiera dos, las dos harían la consulta de cambios y mandarían los mismos pedidos. Para evitarlo habría que coordinarlas, y no ganaríamos nada porque Rumbo limita los pedidos igual.

Rumbo permite 60 pedidos por minuto. La consulta de cambios usa uno por minuto, y si hay muchos pedidos para mandar, los que no entran se mandan en la vuelta siguiente.

La URL, el `client_id` y el `client_secret` van en variables de entorno, nunca en el repositorio.

## Alternativas que descartamos
- Podíamos mover el stock en el momento, sin esperar a Rumbo. La transferencia se veía hecha enseguida, pero si Rumbo después no podía hacer el traslado, había que devolver unidades que el destino quizás ya había vendido.
- Podíamos mover el stock cuando Rumbo reserva, sin seguir el viaje. Era más simple, pero el destino veía mercadería que todavía no había llegado, y si el viaje fallaba nuestro sistema no se enteraba.
- Podíamos mostrarle al usuario las franjas para que eligiera una. Le daba más control, pero agregaba un paso a cada transferencia y una pantalla más. Además la lista puede quedar vieja, porque otro grupo puede tomar el último lugar mientras el usuario mira, y tendríamos que volver a preguntarle.
- Podíamos rechazar la transferencia si la franja de la hora pedida no tenía lugar, pero el usuario tenía que volver a crearla probando otra hora. Preferimos reservar la siguiente franja con lugar. El usuario ve en la transferencia a qué hora llega y, si no le sirve, la cancela.
- Podíamos seguir probando contra un Rumbo falso nuestro, que usamos mientras no estaba el real. Ahora que está publicado, mantener el falso al día con cada versión de Rumbo era trabajo de más, y los tests con un servidor dentro de cada test cubren los mismos casos.

## Consecuencias
- Las unidades quedan reservadas en el origen hasta que el traslado se completa, se cancela o falla, y eso puede llevar varios días.
- La transferencia puede llegar después de la hora que pidió el usuario si esa franja ya estaba llena. El usuario lo ve en la transferencia y puede cancelarla.
- Nos enteramos de los cambios con hasta 60 segundos de atraso.
- Cada franja tiene un cupo que compartimos con los otros grupos. Las transferencias que creamos para probar ocupan lugar, así que las cancelamos al terminar.
- `EN_CURSO` y `COMPLETADO` los marca un operador de Rumbo, así que el viaje completo no avanza solo.
- Para probar las transferencias de punta a punta hace falta internet, porque Rumbo es un servicio publicado.
- Hay que mantener el adaptador y la copia del contrato de Rumbo al día cada vez que publiquen un cambio.
