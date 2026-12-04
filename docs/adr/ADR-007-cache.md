# ADR-007 — Caché de sucursales y usuarios (D7)

## Estado
Aceptado.

## Contexto
Para elegir qué cachear buscamos datos que se lean mucho y cambien poco. Lo que está en la caché no se actualiza cuando el dato cambia, sino que se sigue mostrando hasta que vence. Por eso solo sirve para datos en los que mostrar algo de hace unos segundos no es un problema.

El stock no cumple eso. Cambia con cada reserva, cada traslado y cada ajuste, y mostrar un disponible viejo confundiría a quien está por transferir. Lo dejamos siempre en MySQL, que además es la única fuente que puede usarse para decidir una reserva.

Los datos de las sucursales y la lista de usuarios de cada una sí lo cumplen.

Las sucursales (nombre y dirección) casi nunca cambian, solo cuando se abre una sucursal o se muda. Y se leen todo el tiempo, porque todas las pantallas tienen un selector de sucursal, la sección de sucursales las muestra y Transferencias pide las dos sucursales (origen y destino) en cada transferencia que crea, ya que Rumbo necesita sus direcciones.

La lista de usuarios de la empresa (nombre, email, rol y sucursal) cambia solo cuando entra o se va alguien, o cuando alguien cambia de rol o de sucursal. Y como cualquier usuario puede ver a todos los demás, el panel de usuarios se consulta seguido.

## Decisión

### Qué guardamos
Usamos Memcached, con el patrón cache-aside. El servicio busca primero en la caché; si está (hit), la devuelve, y si no está (miss), la busca en su MySQL, la guarda en la caché y la devuelve. Lo usan dos servicios, cada uno con sus propias claves:

| Servicio | Consulta | Clave | Vigencia |
|---|---|---|---|
| Sucursales | Una sucursal (`GET /api/branches/{id}`), la usan Transferencias y el frontend | `SUCURSAL:{id}` | 60 segundos |
| Sucursales | Todas las sucursales (`GET /api/branches`) | `SUCURSALES` | 60 segundos |
| Usuarios | Todos los usuarios (`GET /api/users`), también filtrados por sucursal (`?branchId={id}`) | `USUARIOS` | 60 segundos |

Las claves llevan el tipo de dato además del id, así no se pisan entre sí. El valor se guarda como JSON. El filtro de usuarios por sucursal se hace sobre la lista completa que quedó en la caché, así que no necesita una clave propia.

De los usuarios guardamos solo id, nombre, email, rol y sucursal. La contraseña nunca entra en la caché, ni siquiera su hash.

Cuando un dato cambia no borramos la clave, así que la caché sigue mostrando el dato viejo hasta que vence. Por eso una sucursal que se mudó o un vendedor nuevo tardan como mucho 60 segundos en aparecer.

### Cómo se arma en el código
La caché es un repositorio más. El repositorio con caché implementa la misma interfaz que el de MySQL y lo tiene adentro. Primero busca en Memcached y, si no encuentra, le pide el dato al de MySQL. El service no sabe si hay caché o no.

Con una variable de entorno (`CACHE_ENABLED`) elegimos al arrancar qué repositorio se usa, el que tiene caché o directamente el de MySQL. Así medimos el sistema con y sin caché usando el mismo código.

### La caché nunca decide
El login siempre lee el usuario de MySQL, porque necesita el hash de la contraseña. Los permisos salen del token ([ARCHITECTURE](../ARCHITECTURE.md), sección 4) y no de la caché. Así, aunque la caché mostrara un dato de hace unos segundos, nadie gana ni pierde permisos por eso.

### Si Memcached se cae
Como la caché no es la fuente de verdad, si se cae el sistema sigue andando. Si la lectura de Memcached falla, el repositorio no devuelve un error, sino que lo registra en el log y va directo a MySQL, como si fuera un miss. Si después falla el guardado en Memcached, lo ignora. De esta forma el que consulta nunca recibe un `500` por la caché.

### Cómo medimos que sirve
Usuarios y Sucursales exponen en `/metrics` contadores de aciertos y fallos de caché (cada fallo es una consulta que fue a MySQL) y de errores de Memcached.

El porcentaje de aciertos lo calcula Grafana con esos contadores, y el tiempo de respuesta de cada consulta (promedio y p95) sale del histograma `request_duration_seconds` de esa ruta ([ADR-011](ADR-011-observabilidad.md)).

Para comparar, corremos la misma prueba de carga dos veces, una con `CACHE_ENABLED=false` y otra con la caché prendida. En la prueba hay usuarios abriendo la sección de sucursales y el panel de usuarios, y creando transferencias al mismo tiempo. Esperamos que con caché baje el tiempo de esas consultas y que los MySQL de Usuarios y Sucursales reciban muchas menos.

Lo medimos con tres corridas de 20 segundos por caso ([ADR-013](ADR-013-capacidad-y-costos.md)). Con caché, esos MySQL recibieron un 99,9 % menos de consultas, de unas 10.000 a unas 10 por corrida, porque sin caché cada pedido es un `SELECT`. Las tres consultas atendieron más pedidos por segundo (entre 25 % y 52 % más) y bajaron el p95 (entre 16 % y 39 %). La que más mejora es la lista de todas las sucursales, y la que menos es una sucursal por id, porque buscar una fila por su clave ya es muy rápido en MySQL. Las corridas con carga varían bastante entre sí, porque con 20 pedidos a la vez el límite lo pone la notebook y no MySQL.

Por eso medimos también lo que tarda cada consulta sola, con un pedido por vez durante 20 segundos, alternando sin caché y con caché, tres veces cada uno. El tiempo adentro del servicio sale del histograma y no incluye el gateway ni la red:

| Consulta | Sin caché | Con caché | Diferencia |
|---|---|---|---|
| `/api/branches` | 1,01 ms | 0,44 ms | 56 % menos |
| `/api/branches/1` | 1,40 ms | 0,47 ms | 66 % menos |
| `/api/users?branchId=1` | 0,96 ms | 0,57 ms | 41 % menos |

En las tres consultas, la corrida más lenta con caché tardó menos que la más rápida sin caché.

Con esos tiempos no se podía sacar el p95 del servicio, porque los rangos que trae el histograma de Prometheus empiezan en 5 ms y todas las respuestas caían en el primero. En Usuarios y Sucursales sumamos rangos desde 0,2 ms y repetimos la medición esa misma noche:

| Consulta | p95 sin caché | p95 con caché | Diferencia |
|---|---|---|---|
| `/api/branches` | 2,50 ms | 1,71 ms | 32 % menos |
| `/api/branches/1` | 8,10 ms | 2,53 ms | 69 % menos |
| `/api/users?branchId=1` | 4,24 ms | 2,47 ms | 42 % menos |

En cada vuelta el p95 con caché fue más bajo que el de la vuelta sin caché, salvo la lista de sucursales en la primera vuelta, que empató en 1,99 ms. El promedio también volvió a bajar con caché en las 9 vueltas. Para verlo en vivo está `pruebas/cache/demo.ps1`, que hace una fase sin caché y otra con caché, y la baja se ve en el panel de duración de Grafana.

Para el que consulta a través del gateway la caché casi no se nota, porque el gateway y la red de Docker suman más tiempo que la consulta. A la mañana, con la notebook tranquila, con caché tardó entre 2,8 y 3,8 ms y sin caché entre 3,9 y 5,2 ms, y en los usuarios casi no hubo diferencia. A la noche la notebook estaba más cargada, y las respuestas tardaron entre 4 y 16 ms y variaron tanto que del lado del cliente no se ve la diferencia. La caché hace más rápida la consulta, pero lo que más le sirve al sistema es que le saca casi toda la carga a MySQL.

## Alternativas que descartamos
- Cachear el stock de cada sucursal. Es la consulta más pesada, pero el stock cambia con cada reserva, traslado y ajuste, así que la caché mostraría un disponible viejo casi siempre.
- Cachear el catálogo de productos. Casi no cambia, pero traer un producto por id ya es muy rápido en MySQL y la caché casi no se notaría.

## Consecuencias
- Un cambio en una sucursal o en un usuario tarda hasta 60 segundos en verse. Para estos datos (una dirección, un usuario nuevo) lo aceptamos.
- Si un usuario cambia de sucursal, puede seguir apareciendo en la vieja hasta 60 segundos, y sus permisos cambian recién cuando vuelve a hacer login, porque van en el token.
- Usuarios y Sucursales tienen una dependencia más y dos caminos (con y sin caché), y hay que probar los dos.
- Memcached no guarda nada en disco. Si se reinicia, arranca vacía y se vuelve a llenar con las consultas.
