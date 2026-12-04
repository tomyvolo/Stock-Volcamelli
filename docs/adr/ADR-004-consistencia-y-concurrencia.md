# ADR-004 — Consistencia y concurrencia (D4)

## Estado
Aceptado.

## Contexto
La operación que no puede duplicar ni perder información es mover stock por una transferencia. Si se duplica, una sucursal recibe unidades que no existen; si se pierde, desaparecen unidades del origen o quedan reservadas para siempre.

Esa operación cruza tres piezas que no comparten base: Transferencias (MongoDB), Inventario (MySQL, con dos instancias) y Rumbo, que es de otro grupo. No hay una transacción que cubra las tres. Además pasan cosas al mismo tiempo: dos vendedores transfieren el mismo producto desde la misma sucursal, un admin ajusta el stock mientras se reserva, las dos instancias de Inventario leen la misma cola y RabbitMQ puede entregar un mensaje dos veces.

## Decisión

### Cómo se mueve el stock
La transferencia se hace en pasos, y cada paso es una transacción local en el MySQL de Inventario:

1. Al crear la transferencia, Inventario reserva las unidades en el origen. Suben las reservadas y baja el disponible, pero el total no cambia.
2. Cuando el traslado llega, Inventario resta del origen, suma al destino y anota un movimiento en cada sucursal, todo en la misma transacción.
3. Si el traslado se rechaza, se cancela o no se hace, Inventario libera la reserva y el origen vuelve a tener esas unidades disponibles.

Los tres pasos se identifican con el id de la transferencia. Entre un paso y otro el stock siempre queda en un estado válido, porque las unidades están en el origen, reservadas o ya en el destino, y nunca en dos lugares ni en ninguno.

### Concurrencia sobre el mismo stock
Reservar, liberar, confirmar y ajustar leen la fila de stock del producto en la sucursal con `SELECT ... FOR UPDATE`, dentro de una transacción. Si dos pedidos tocan la misma fila, el segundo espera a que el primero termine y recién ahí ve el disponible. Por eso, con 5 disponibles y dos transferencias de 4 al mismo tiempo, una queda `RESERVADA` y la otra `SIN_STOCK` (CA-13).

Al reservar, bloqueamos primero la fila de stock y recién después buscamos si la transferencia ya tenía reserva. Al principio lo hacíamos al revés, y el test de integración nos mostró el problema. Buscar con `FOR UPDATE` una reserva que todavía no existe bloquea también el lugar donde se va a insertar, así que dos reservas al mismo tiempo se esperaban una a la otra (un deadlock) y MySQL cancelaba una. Con el orden viejo, de 20 reservas al mismo tiempo sobre un stock de 10 se guardó una sola. Las otras 19 fallaron con `Error 1213: Deadlock found`, y cada una habría sido una transferencia `FALLIDA` aunque había stock de sobra. Con el orden nuevo, las reservas del mismo producto hacen fila desde el primer paso y el test pasa.

Entre productos distintos todavía puede haber un deadlock, porque sus reservas nuevas pueden caer en el mismo lugar de la tabla. En ese caso MySQL cancela una de las dos transacciones y deshace todo lo que hizo, así que la repetimos entera, hasta 3 veces (error `1213`). Es lo que recomienda MySQL para cualquier transacción con bloqueos.

La base también controla. Las columnas de total y reservado no admiten negativos, y un `CHECK` impide que lo reservado supere al total. Si el código tuviera un error, la base rechazaría el cambio en lugar de guardar un stock imposible.

Confirmar toca dos filas, la del origen y la del destino. Las bloqueamos siempre en el mismo orden, primero la de la sucursal con id menor, para que dos transferencias entre las mismas sucursales en sentidos opuestos no se queden esperando una a la otra.

Los tests unitarios usan un repositorio en memoria, que no tiene bloqueos ni transacciones, así que esto lo probamos contra MySQL de verdad. El test de integración de reservas (`services/reservations/reservations_integration_test.go`) corre contra el MySQL de Inventario. Manda 20 reservas de 1 unidad al mismo tiempo sobre un stock de 10 y comprueba que se reservan exactamente 10, que la misma reserva mandada dos veces a la vez se aplica una sola vez y que liberar devuelve las unidades. Necesita Docker levantado, y si no está la variable `INVENTARIO_TEST_DSN` se saltea. Lo corrimos 3 veces seguidas con el código actual y pasó siempre; con el código viejo falló desde la primera corrida.

Las consultas no bloquean, así que ver el stock no espera a nadie. Puede mostrar el disponible de un instante antes, pero lo que decide es la reserva, que lo vuelve a leer con el bloqueo.

Transferencias corre en una sola instancia. Cada cambio de una transferencia (lo que pide el usuario y lo que hacen los procesos de fondo) la vuelve a leer y la guarda con el lock en memoria de esa transferencia, así una cancelación del usuario y una respuesta de Rumbo no se pisan. Usamos un lock por transferencia y no uno para todas porque el proceso de fondo lo tiene tomado mientras espera a Rumbo, que puede tardar varios segundos. Con un solo lock, la cancelación de cualquier otra transferencia esperaba hasta que el gateway cortaba con `503`. Esto todavía pasa cuando el usuario cancela justo la transferencia que se está mandando a Rumbo. En ese caso espera esa respuesta y sus reintentos (hasta 18 segundos si Rumbo no contesta, [ADR-010](ADR-010-resiliencia.md)), puede ver un `503`, y la cancelación se aplica igual en cuanto el proceso suelta la transferencia. Alcanza con locks en memoria porque corre una sola instancia ([ADR-009](ADR-009-consumo-de-rumbo.md)).

### Que nada se haga dos veces
Si el pedido de reserva llega dos veces, no se duplica, porque la reserva tiene como clave el id de la transferencia y la segunda vez devuelve la reserva que ya existe.

Con los eventos de RabbitMQ (`TrasladoCompletado` o `TrasladoCancelado`), Inventario guarda el id de cada evento que procesó en la misma transacción que el cambio de stock. Si un evento llega repetido, ya está anotado y no hace nada. Si las dos instancias lo procesan a la vez, solo una lo aplica (CA-15).

La reserva y la cancelación en Rumbo van con `Idempotency-Key` ([ADR-009](ADR-009-consumo-de-rumbo.md)).

Para que un dato viejo de Rumbo no pise uno nuevo, Transferencias guarda la fecha del último dato que aplicó y descarta los más viejos. Así una transferencia nunca vuelve a un estado anterior.

### Que nada se pierda
Si Inventario no responde al reservar, no sabemos si reservó, y la transferencia queda `FALLIDA`. Un proceso de fondo le pide a Inventario que libere hasta que responde. Si la liberación llega antes que la reserva, Inventario la anota como liberada y rechaza la reserva cuando llega tarde (CA-14).

Si Transferencias no puede guardar la transferencia después de reservar, queda una reserva sin transferencia. Transferencias la libera en el momento, pero lo intenta una sola vez. Si Inventario tampoco responde, la reserva queda huérfana y hay que liberarla a mano. Este caso no está resuelto.

Si Rumbo no responde, la transferencia sigue `RESERVADA` y se reintenta con la misma clave. A las 24 horas queda `RECHAZADA` y se libera ([ADR-009](ADR-009-consumo-de-rumbo.md)).

Si Inventario se cae mientras procesa un evento, la transacción no se guardó. Como Inventario confirma el mensaje recién después de guardar y este no lo confirmó, RabbitMQ se lo vuelve a entregar. Si ya lo había guardado, el id del evento evita que se repita.

Si RabbitMQ se reinicia, los eventos que Inventario todavía no procesó estaban en las colas. Las colas son durables y los mensajes persistentes, así que esos eventos pendientes siguen ahí.

Un evento que no se puede procesar (por ejemplo, confirmar una reserva ya liberada) no se arregla reintentándolo. Va a la cola de errores y queda en el log para que lo revisemos ([ADR-016](ADR-016-comunicacion-entre-servicios.md)).

Si RabbitMQ no está cuando hay que publicar, el cambio ya está guardado pero el evento no salió. Por eso Transferencias guarda la marca de eventos por publicar junto con el cambio de estado, y un proceso de fondo los vuelve a publicar cada 10 segundos hasta que salen. Si salen dos veces, Inventario no los aplica de nuevo porque la reserva ya está liberada o confirmada ([ADR-016](ADR-016-comunicacion-entre-servicios.md)).

Si RabbitMQ acepta el evento pero no hay una cola de Inventario enlazada, RabbitMQ lo descarta, y Transferencias lo da por publicado y saca la marca. Este caso tampoco está resuelto, porque la reserva queda activa y hay que liberarla a mano ([ADR-016](ADR-016-comunicacion-entre-servicios.md)).

Salvo los eventos que van a la cola de errores, que revisamos nosotros, y esos dos casos que no están resueltos, lo que no se pudo hacer en el momento lo reintenta un proceso de fondo. Mientras tanto las unidades quedan reservadas en el origen, así que no se pierden.

## Alternativas que descartamos
- Una transacción distribuida entre Transferencias e Inventario. Haría todo en un paso, pero ninguna de las herramientas que usamos la ofrece entre MongoDB y MySQL, y si un servicio se cae en el medio, las filas quedan bloqueadas hasta que vuelve.
- Control optimista, o sea, guardar una versión en cada fila y reintentar si cambió. No bloquea, pero con muchas transferencias del mismo producto al mismo tiempo la mayoría tendría que reintentar. Con `FOR UPDATE` la espera es corta, porque cada transacción toca una o dos filas.
- Controlar el stock solo en el código. Era más simple, pero un error nuestro podía dejar un stock negativo guardado. Con el `CHECK` y las columnas sin signo, la base lo rechaza.
- Una tabla de eventos pendientes (outbox completo). En Transferencias alcanza con una marca en el mismo documento de la transferencia ([ADR-016](ADR-016-comunicacion-entre-servicios.md)).

## Consecuencias
- Las unidades de una transferencia quedan reservadas hasta que termina, que puede ser varios días.
- Una consulta de stock puede mostrar el disponible de un instante antes; si alguien reserva en ese momento, la transferencia del otro puede quedar `SIN_STOCK`.
- Entre que Rumbo informa que el traslado llegó y el destino ve las unidades pasan hasta 60 segundos, más lo que tarde el evento en la cola.
- Si RabbitMQ está caído, las unidades de los traslados que terminan mientras tanto siguen reservadas hasta que vuelve. Después el proceso de fondo publica los eventos en su vuelta siguiente.
- Transferencias tiene que seguir corriendo en una sola instancia.
