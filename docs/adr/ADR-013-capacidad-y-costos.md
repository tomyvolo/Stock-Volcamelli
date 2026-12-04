# ADR-013 — Capacidad y costos (D13)

## Estado
Aceptado.

## Contexto
Necesitamos saber cuánta carga aguanta el sistema, qué se satura primero y cuánto cuesta tenerlo andando. También queremos comprobar con números dos decisiones que tomamos: que la caché de sucursales y usuarios sirve ([ADR-007](ADR-007-cache.md)) y que tener dos instancias de Inventario ayuda ([ADR-012](ADR-012-balanceo-de-carga.md)).

## Decisión

### Herramienta
Escribimos un generador de carga propio en Go, en [`pruebas/carga`](../../pruebas/carga/main.go). Usa un worker pool, es decir, una cantidad fija de goroutines que toman pedidos de un channel y los mandan al gateway. Cada pedido lleva un `context.WithTimeout` de 2 segundos (el mismo timeout del gateway), para que un pedido colgado no frene la prueba.

Le pasamos una o varias cantidades de workers y corre una prueba por cada una, de menor a mayor. Al terminar muestra una tabla con una fila por cantidad: pedidos por segundo, percentiles de duración (p50, p95, p99 y máximo), porcentaje de errores y si cumple el objetivo de [ADR-011](ADR-011-observabilidad.md). Debajo detalla los errores (sin respuesta a tiempo o el código que respondió) y la capacidad, que es la cantidad más alta antes de la primera que no cumple. Como los pedidos por segundo varían entre corridas, también muestra el máximo que se atendió dentro del objetivo y con cuántos workers.

```bash
cd pruebas/carga
TOKEN=<token> go run . -workers 10,25,50,100,200 -duracion 20s
```

El p95 que da el generador es lo que ve quien consulta, de punta a punta. Prometheus nos da además el p95 de cada servicio por separado (`request_duration_seconds`), y con eso vemos en qué pieza se va el tiempo.

Todas las pruebas entran por el gateway con un token, igual que un usuario real.

### Escenarios
El escenario principal son las consultas del contrato, que simula al otro grupo y a nuestras pantallas consultando el stock de una sucursal. Con él vemos cuántas consultas por segundo aguanta el sistema dentro del objetivo de 500 ms de p95 ([ADR-011](ADR-011-observabilidad.md)). Ese mismo escenario lo corremos con una sola instancia de Inventario y con dos, para ver si la segunda instancia sube la capacidad.

Para sucursales y usuarios simulamos usuarios que abren la sección de sucursales y crean transferencias (cada transferencia pide dos sucursales), una vez con `CACHE_ENABLED=false` y otra con la caché prendida. Así medimos cuánto mejora la caché y cuántas consultas les saca a los MySQL de Usuarios y Sucursales. Los resultados de estos escenarios están más abajo.

En las reservas concurrentes simulamos muchas transferencias del mismo producto y la misma sucursal al mismo tiempo, mientras siguen las consultas. Con esto queremos ver cuánto aguantan las reservas con `FOR UPDATE` sobre la misma fila y comprobar que el stock nunca queda negativo. Que no se reserva de más lo prueba el test de integración ([ADR-004](ADR-004-consistencia-y-concurrencia.md)), pero la capacidad todavía no la medimos.

Por último, en la búsqueda hacemos búsquedas con texto y filtro de proveedor, para ver cómo responde Solr y cuánto se atrasa mientras se modifican productos. Este escenario se mide con Solr.

En cada escenario subimos la carga de a poco (de 10 a 200 workers) hasta que el p95 pasa los 500 ms o aparecen errores, y tomamos ese punto como la capacidad máxima.

Rumbo no participa de las pruebas. Levantamos Transferencias sin la URL de Rumbo, así las transferencias quedan `RESERVADA` y no le mandamos nada. No queremos cargar el servicio de otro grupo ni ocupar el cupo de sus franjas, que comparten todos los grupos, y además lo que queremos medir es nuestro sistema, o sea, la reserva en Inventario.

### Qué registramos
En cada corrida anotamos el p95, los pedidos por segundo y el porcentaje de errores (del generador y de Prometheus), la CPU y la memoria de cada contenedor (`docker stats`) y los pedidos por instancia. También anotamos en qué máquina corrimos, para que los números se puedan comparar.

## Resultados de la primera medición

Corrimos en una notebook con AMD Ryzen 7 7730U (8 núcleos, 16 hilos) y 15 GB de RAM, con Windows 11 y Docker Desktop 29.2.1 (16 CPU y 7,4 GB asignados a Docker). El sistema y el generador corren en la misma máquina, así que compiten por la CPU.

Medimos `main` en `2c5d0fd`, levantado desde cero con `docker compose up --build -d`.

La ruta es `GET /api/branches/1/stock` (el stock de una sucursal, que es una consulta del contrato), con un token válido. Cada corrida dura 20 segundos, después de 5 segundos de calentamiento.

### Dos instancias de Inventario
| Workers | Pedidos por segundo | p50 | p95 | p99 | Errores |
|---|---|---|---|---|---|
| 10 | 245 | 40 ms | 50 ms | 61 ms | 0 % |
| 25 | 444 | 53 ms | 77 ms | 91 ms | 0 % |
| 50 | 524 | 92 ms | 128 ms | 154 ms | 0 % |
| 100 | 798 | 120 ms | 177 ms | 233 ms | 0 % |
| 200 | 834 | 206 ms | 502 ms | 825 ms | 0 % |

### Una instancia de Inventario (`inventario2` apagada)
| Workers | Pedidos por segundo | p50 | p95 | p99 | Errores |
|---|---|---|---|---|---|
| 10 | 240 | 40 ms | 52 ms | 67 ms | 0 % |
| 50 | 593 | 79 ms | 125 ms | 156 ms | 0 % |
| 100 | 426 | 162 ms | 821 ms | 2004 ms | 1,84 % |
| 200 | 919 | 199 ms | 468 ms | 618 ms | 0 % |

### Repetición con 100 workers
Como con 100 workers aparecieron errores con una instancia y no con dos, repetimos cada caso tres veces, con corridas de 30 segundos:

| Caso | Corrida | Pedidos por segundo | p95 | p99 | Errores |
|---|---|---|---|---|---|
| Dos instancias | 1 | 683 | 253 ms | 353 ms | 0 % |
| Dos instancias | 2 | 592 | 298 ms | 396 ms | 0 % |
| Dos instancias | 3 | 446 | 471 ms | 2000 ms | 1,78 % |
| Una instancia | 1 | 688 | 233 ms | 324 ms | 0 % |
| Una instancia | 2 | 417 | 494 ms | 2000 ms | 1,52 % |
| Una instancia | 3 | 645 | 271 ms | 342 ms | 0 % |

Los errores son pedidos que pasaron los 2 segundos sin respuesta, y aparecen tanto con una instancia como con dos. En la tercera corrida con dos instancias, Prometheus marcó un p95 de 1033 ms en el gateway y de 247 ms en Inventario, así que el tiempo se iba antes o después de llegar a Inventario.

### Uso de recursos con 100 workers
| Contenedor | CPU con dos instancias | CPU con una instancia |
|---|---|---|
| gateway | 466 % | 312 % |
| mysql-logs | 286 % | 162 % |
| inventario1 | 88 % | 89 % |
| inventario2 | 91 % | — |
| mysql-inventario | 68 % | 38 % |
| nginx | 23 % | 13 % |

(100 % equivale a un núcleo entero.)

### Qué encontramos
Lo primero que se saturó fue la escritura de logs, y no el MySQL de Inventario. Cada consulta escribe tres filas en `app_logs`, cada una con un `INSERT` sincrónico: el gateway escribe al recibir y al responder, e Inventario al atender. Con 100 workers, el MySQL de logs llegó a su máximo de conexiones (`max_connections` = 151, `Max_used_connections` = 152). Pasa porque GORM abre conexiones sin tope en cada servicio, y entre el gateway y las dos instancias superan ese máximo. A partir de ahí los `INSERT` fallan con `Error 1040: Too many connections`:

| Servicio | Logs que no se pudieron guardar |
|---|---|
| gateway | 27.337 |
| inventario1 | 11.905 |
| inventario2 | 2.680 |

Esto nos trae tres problemas. Primero, la latencia, porque cada pedido espera sus `INSERT` y, cuando el MySQL de logs se traba, algunos pedidos pasan los 2 segundos; esos son los errores de las tablas. Segundo, bajo carga se pierden logs, así que la traza de algunos pedidos queda cortada. Y tercero, el gateway es el contenedor que más CPU usa, porque escribe dos logs por pedido y reintenta conexiones.

La segunda instancia de Inventario hoy no sube la capacidad. Con una y con dos instancias los números son parecidos, y la variación entre corridas es mayor que la diferencia entre los dos casos. Inventario no está saturado (usa cerca de un núcleo por instancia) y su MySQL tampoco (entre 38 % y 68 %). Donde sí sirve la segunda instancia es en la disponibilidad, porque con una apagada las consultas siguen respondiendo ([ADR-012](ADR-012-balanceo-de-carga.md)).

En cuanto a la capacidad dentro del objetivo, con hasta 50 workers (alrededor de 520 a 590 consultas por segundo) el p95 queda debajo de 130 ms y no hay errores. Con 100 workers el p95 queda debajo de 500 ms, pero algunas corridas tienen entre 1,5 % y 1,8 % de errores, que es más que el 1 % que permite el objetivo de disponibilidad. Con 200 workers el p95 ronda los 500 ms. Por eso tomamos como capacidad unas 500 consultas por segundo en esta máquina, hasta resolver el límite de los logs.

### Límite que esperábamos y lo que pasó
Creíamos que el primer límite iba a ser el MySQL de Inventario, porque las dos instancias usan la misma base. Con las consultas del contrato no pasó, ya que la base de Inventario no llega al 70 % de CPU. Esa hipótesis sigue abierta para las reservas con `FOR UPDATE`, que todavía no podemos medir.

### Qué hicimos con esto
Pasamos la escritura de logs a segundo plano y por lotes. Ahora `Write` deja el log en una cola, y una sola goroutine por servicio los inserta de a 100, o cada segundo ([ADR-011](ADR-011-observabilidad.md)). Así el pedido no espera al MySQL de logs, y cada servicio usa una conexión para sus logs en lugar de una por pedido. Si la cola se llena, el log sale solo por consola.

Con ese cambio repetimos la medición (más abajo). Nos queda pendiente correr el generador en otra máquina cuando el sistema esté desplegado, para que no compita por la CPU.

## Resultados de la segunda medición

Usamos la misma notebook, pero esta vez Docker Desktop 29.9.2 tenía asignados 4 CPU y 7,7 GB (en la primera medición tenía 16). Corren los 21 contenedores, incluidos el frontend, el asistente y el servidor MCP. Por eso no comparamos los números absolutos con los de la primera medición, sino qué se satura primero.

Medimos `develop` en `18c3bab` más los cambios que estábamos probando, que incluyen los logs en segundo plano, levantado con `docker compose up -d --build`. El gateway corrió con `RATE_LIMIT_PER_MINUTE=0`, porque todos los pedidos salen de la misma IP y el control de tráfico los habría cortado ([ADR-010](ADR-010-resiliencia.md)).

La ruta y las corridas son las mismas de la primera medición.

### Consultas del contrato
| Workers | Instancias | Pedidos por segundo | p50 | p95 | p99 | Errores |
|---|---|---|---|---|---|---|
| 10 | Dos | 373 | 21 ms | 60 ms | 95 ms | 0 % |
| 25 | Dos | 472 | 44 ms | 114 ms | 184 ms | 0 % |
| 50 | Dos | 530 | 81 ms | 199 ms | 283 ms | 0 % |
| 100 | Dos | 467 | 183 ms | 482 ms | 651 ms | 0 % |
| 200 | Dos | 450 | 345 ms | 1137 ms | 1513 ms | 3,69 % |
| 10 | Una | 506 | 16 ms | 41 ms | 61 ms | 0 % |
| 50 | Una | 545 | 80 ms | 193 ms | 267 ms | 0 % |
| 100 | Una | 502 | 174 ms | 429 ms | 570 ms | 0 % |
| 200 | Una | 483 | 366 ms | 867 ms | 1152 ms | 1,27 % |

### Uso de recursos con 100 workers
| Contenedor | CPU con dos instancias | CPU en la primera medición |
|---|---|---|
| mysql-inventario | 68 % | 68 % |
| gateway | 55 % | 466 % |
| inventario1 | 34 % | 88 % |
| inventario2 | 35 % | 91 % |
| mysql-logs | 29 % | 286 % |
| nginx | 18 % | 23 % |

### Qué encontramos
Los logs dejaron de ser el límite. En las nueve corridas no se perdió ningún log, porque ningún servicio escribió en consola que la cola estuviera llena o que un lote no se pudiera guardar. El MySQL de logs llegó a usar 11 conexiones de sus 151 (en la primera medición se había quedado sin ninguna libre), y la CPU del gateway y del MySQL de logs bajó a la décima parte.

El nuevo límite pasaron a ser las conexiones al MySQL de Inventario. Con 200 workers, los errores son `500` de Inventario con `Error 1040: Too many connections`. Las dos instancias comparten la base, GORM abre conexiones sin tope, y entre las dos pasan las 151. Con una instancia hay menos errores porque una sola abre menos conexiones. Es el mismo problema que habíamos tenido con los logs. Lo arreglamos poniendo un tope de 50 conexiones por instancia (`SetMaxOpenConns`, en `database/connection.go`), así entre las dos quedan 100 y los pedidos que sobran esperan una conexión libre en lugar de fallar. Después volvimos a medir con Inventario reconstruido y dos instancias:

| Workers | Corrida | Pedidos por segundo | p95 | p99 | Errores |
|---|---|---|---|---|---|
| 100 | 1 | 488 | 423 ms | 566 ms | 0 % |
| 200 | 1 | 449 | 938 ms | 1607 ms | 0,10 % |
| 200 | 2 | 356 | 1211 ms | 1565 ms | 0,28 % |
| 200 | 3 | 459 | 886 ms | 1451 ms | 0,04 % |

No hubo ningún `500` ni ningún `Too many connections`, y la base usó como mucho 101 conexiones, que son las 100 de Inventario más la que usamos nosotros para mirarla. Los pocos errores que quedan son pedidos que pasaron los 2 segundos esperando, y están por debajo del 1 % que permite el objetivo. Con 200 workers el p95 sigue arriba de 500 ms, porque esa carga ya es más de lo que aguanta esta máquina.

La segunda instancia sigue sin subir la capacidad en una sola máquina, y con una o con dos los números son parecidos. Ningún contenedor llega a un núcleo, y entre todos usan unos 2,7 de los 4 núcleos que tiene Docker. Creemos que el resto se va en el generador y en la red de Docker Desktop entre Windows y los contenedores, que `docker stats` no muestra.

La capacidad dentro del objetivo llega hasta 100 workers, con entre 470 y 500 consultas por segundo, p95 debajo de 500 ms y sin errores. Es la misma capacidad que en la primera medición con la cuarta parte de los núcleos, y ahora sin perder logs.

### Caché de Sucursales y Usuarios, con y sin
Probamos las tres consultas que pasan por la caché ([ADR-007](ADR-007-cache.md)) con 20 workers. Para cada caso recreamos solo Usuarios y Sucursales con `CACHE_ENABLED`, calentamos 5 segundos y corrimos tres veces 20 segundos. Como consultas a MySQL contamos los `SELECT` que registró cada base durante la corrida (`Com_select`). La tabla muestra el promedio de las tres corridas.

| Consulta | Caché | Pedidos por segundo | p95 | Consultas a MySQL por corrida |
|---|---|---|---|---|
| Todas las sucursales (`GET /api/branches`) | No | 503 | 103 ms | 10.085 |
| Todas las sucursales | Sí | 766 | 63 ms | 11 |
| Una sucursal (`GET /api/branches/1`) | No | 592 | 74 ms | 11.872 |
| Una sucursal | Sí | 741 | 62 ms | 12 |
| Usuarios de una sucursal (`GET /api/users?branchId=1`) | No | 603 | 78 ms | 12.090 |
| Usuarios de una sucursal | Sí | 765 | 62 ms | 11 |

En las 18 corridas no hubo ningún error.

La caché le saca a MySQL el 99,9 % de las consultas. Sin caché cada pedido es un `SELECT`, y con caché quedan unas 10 por corrida. Era lo que más buscábamos, porque así los MySQL de Usuarios y Sucursales quedan libres para el login y las escrituras.

Además, las tres consultas responden mejor. Con todas las sucursales se atendieron un 52 % más de pedidos por segundo y el p95 bajó un 39 %. Con una sucursal por id y con los usuarios hubo entre 25 % y 27 % más pedidos, y el p95 quedó entre 16 % y 20 % más bajo. La que menos mejora es una sucursal por id, porque buscar una fila por su clave ya es muy rápido en MySQL.

Las corridas varían mucho entre sí. Con caché, la lista de sucursales hizo entre 583 y 1015 pedidos por segundo según la corrida. Por eso corrimos tres veces cada caso, y le damos más peso a la baja de consultas, que es igual en las tres.

Antes habíamos medido con una sola corrida y con los logs todavía sincrónicos. En esa medición el p95 era entre siete y once veces más alto, y la consulta de una sucursal había salido apenas peor con caché. Con los logs en segundo plano se ve mejor lo que aporta la caché.

### Cómo escalaríamos
Depende de qué se sature:

1. Si es la escritura de logs (lo que vimos en la primera medición), ya la pasamos a segundo plano y por lotes. Si eso no alcanzara, usaríamos una herramienta pensada para logs en lugar de MySQL.
2. Si son las conexiones a una base (lo que vimos en la segunda medición), ponemos un tope de conexiones por instancia, para que entre todas no pasen el máximo de la base. Inventario ya lo tiene. Si con el tope los pedidos esperan demasiado, subimos `max_connections` de MySQL.
3. Si es la CPU del gateway, agregamos una segunda instancia del gateway detrás de un balanceador. Como no guarda estado, se puede duplicar.
4. Si es la CPU de Inventario, sumamos más instancias detrás de NGINX. Ya están preparadas porque no guardan estado propio, pero cada una suma conexiones a la misma base, así que hay que bajar el tope de cada una.
5. Si son las consultas al MySQL de Inventario, agregamos una réplica de lectura de MySQL para las consultas y dejamos la base principal para reservas y ajustes.
6. Si son las reservas sobre un mismo producto, no se resuelve con más máquinas, porque es un bloqueo sobre la misma fila. Habría que revisar cómo se reserva, y por ahora lo dejamos documentado como límite.

### Costos
Para estimar el costo suponemos que todo corre con Docker Compose en una sola máquina virtual en la nube. Contando servicios, bases, RabbitMQ, Solr, Memcached, NGINX y las herramientas de observabilidad, son unos 20 contenedores. Los que más memoria usan son Solr y los cuatro MySQL. En la medición, cada MySQL usó alrededor de 500 MB y cada servicio en Go menos de 35 MB.

| Recurso | Qué necesitamos | Costo aproximado por mes |
|---|---|---|
| Máquina virtual | 4 vCPU y 8 GB de memoria | Entre 40 y 70 dólares, según el proveedor |
| Disco | 50 GB | Entre 4 y 8 dólares |
| Modelo de lenguaje del asistente ([ADR-018](ADR-018-asistente.md)) | Pocas consultas por día durante la demo | Entre 0 (planes gratuitos) y unos pocos dólares |
| Total | | Entre 45 y 80 dólares por mes |

Los precios son aproximados, y los confirmamos con la calculadora del proveedor que elijamos. Las 4 vCPU salen de la segunda medición, porque con 4 núcleos para Docker el sistema atendió unas 500 consultas por segundo dentro del objetivo, y la memoria de todos los contenedores entra en 8 GB. Si el sistema tuviera que crecer, lo primero que se encarece es la base, porque separar el MySQL de Inventario en una base administrada cuesta bastante más que una máquina virtual.

## Consecuencias
- Los números absolutos dependen de la notebook en la que corrimos, y el generador compitió por la CPU con el sistema. Lo que más nos importa son las comparaciones y qué pieza se satura primero.
- Hay variación entre corridas iguales (con 100 workers, entre 417 y 688 consultas por segundo), así que repetimos las corridas antes de sacar conclusiones.
- Con los logs en segundo plano no se pierden logs bajo carga. A cambio, si un servicio se cierra de golpe, se pierde el último segundo de logs ([ADR-011](ADR-011-observabilidad.md)).
- Con 200 pedidos a la vez, los que sobran esperan una conexión libre a la base de Inventario. Eso sube el tiempo de respuesta, pero ya no se responde `500`, y solo algunos pedidos (menos del 0,3 %) pasan los 2 segundos.
- Ajustamos con estos resultados los números de los objetivos y las alertas ([ADR-011](ADR-011-observabilidad.md)) y los timeouts ([ADR-010](ADR-010-resiliencia.md)).
- Tener todo en una sola máquina es barato, pero si esa máquina se cae, se cae todo el sistema. Para un sistema real habría que repartirlo en varias.
