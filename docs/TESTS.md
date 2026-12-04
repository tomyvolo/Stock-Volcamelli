# Tests

Acá está qué tests tiene el sistema, qué prueba cada uno y cómo correrlos. Al final están las pruebas que hacemos con el sistema levantado (balanceo, caídas, carga, caché), que no son tests automáticos y tienen su resultado en [validacion.md](validacion.md) y en el [postmortem](POSTMORTEM.md).

## Qué tipos de tests hay

| Tipo | Cuántos | Contra qué | Qué necesita |
|---|---|---|---|
| Unitarios de Go | 272 | Repositorios mock en memoria, servidores HTTP de prueba (`httptest`) y versiones falsas de Rumbo, RabbitMQ, el modelo y el gateway | Solo Go. No necesitan Docker ni internet |
| Integración | 12 | Las bases de verdad: el MySQL de Inventario (3), el de Usuarios (3), el de Sucursales (2) y el MongoDB de Transferencias (4) | El sistema levantado y una variable de entorno por servicio |
| Contrato | 5 | El Rumbo real | Internet y las variables `RUMBO_URL`, `RUMBO_CLIENT_ID` y `RUMBO_CLIENT_SECRET` |
| Frontend | 16 | Componentes y funciones de React, con Vitest | `npm install` en `frontend` |

En total hay 289 tests de Go. Los de integración y los de contrato están en los mismos paquetes que los unitarios, pero si no encuentran su variable de entorno se saltean (`SKIP`). Por eso `go test ./...` sin variables corre solo los unitarios y no falla por no tener Docker o internet.

## Cómo están organizados

Cada test está al lado del archivo que prueba, en la misma carpeta y el mismo paquete, como se hace en Go: `users_service_test.go` junto a `users_service.go`. No hay una carpeta aparte de tests.

En los servicios en capas probamos cada capa por separado:

| Capa | Cómo se prueba | Ejemplo |
|---|---|---|
| Controllers | Se arma Gin con las rutas, el service real y el repositorio mock. Con `httptest` se manda el pedido y se revisa el código HTTP y el cuerpo de error del contrato (`code` y `message`) | `users_controller_test.go` |
| Services | Se le pasa al service el repositorio mock en lugar de MySQL y se revisan las reglas y los errores de negocio | `users_service_test.go` |
| Repositorios | Contra la base real, con los tests de integración. Las cachés y Solr, con versiones falsas | `users_integration_test.go`, `users_memcached_test.go` |
| Utils y middlewares | Directo: el hash bcrypt, el token JWT, el control de token y rol del gateway, la API key y el control de tráfico | `jwt_middleware_test.go`, `hash_test.go` |

En Transferencias, que es hexagonal, la capa de entrada es `adaptadores/http`. Se prueba igual, con el `Servicio` real y puertos falsos. El centro (`aplicacion` y `dominio`) se prueba con los falsos de `falsos_test.go`.

Los mocks están escritos a mano, sin librerías: los de los repositorios en `repositories/<entidad>/<entidad>_mock.go`, y los que usa un solo test, dentro del test. Las comprobaciones son `if` con `t.Errorf("Se esperaba…, pero se obtuvo…")`.

## Cómo correrlos

Los comandos son para PowerShell, desde la raíz del repositorio. Los que necesitan claves las leen del `.env` sin mostrarlas.

### Unitarios

En un servicio:

```powershell
cd servicios\inventario
go test ./...
```

En todos los módulos de una vez:

```powershell
foreach ($m in 'gateway','servicios\usuarios','servicios\sucursales','servicios\inventario','servicios\transferencias','servicios\tiempo-real','servicios\asistente','servicios\mcp') { Push-Location $m; go test ./...; Pop-Location }
```

Con `-v` se ve el nombre de cada test. Para contar cuántos pasaron en un servicio:

```powershell
(go test ./... -v | Select-String '^--- PASS').Count
```

Go guarda el resultado de los tests que pasaron. Si el código y el test no cambiaron, no los vuelve a correr y muestra `(cached)` al lado del paquete. Para que corran de nuevo, se agrega `-count=1`.

### Cobertura

`go test ./... -cover` muestra el porcentaje de cada paquete. Los que tienen tests aparecen con `ok` adelante; los que no (modelos, conexiones, `main`) aparecen con `0.0%` y sin `ok`. El porcentaje es de las instrucciones (`statements`) del paquete que ejecutaron los tests.

El objetivo de 80 % lo pusimos sobre las tres carpetas con tests de los servicios en capas: `services` (las reglas), `controllers` (los códigos HTTP) y `utils` (validaciones, token, hash). Se miden juntas, desde la carpeta del servicio:

```powershell
cd servicios\inventario
go test ./services/... ./controllers/... ./utils/... -cover
```

En Usuarios y Sucursales es el mismo comando. En Transferencias, que es hexagonal, las carpetas equivalentes son `aplicacion` (las reglas), `adaptadores/http` (los códigos HTTP) y `adaptadores/rumbo`:

```powershell
cd servicios\transferencias
go test ./aplicacion/ ./adaptadores/http/ ./adaptadores/rumbo/ -cover
```

| Servicio | Carpeta | services / aplicacion | controllers / adaptadores/http | utils | Tests que pasan |
|---|---|---|---|---|---|
| Gateway | `gateway` | | | 80,0 % (token, rol y tráfico) | 19 |
| Usuarios | `servicios\usuarios` | 83,9 % | 81,2 % | 88,2 % | 37 |
| Sucursales | `servicios\sucursales` | 84,2 % | 90,6 % | 100 % | 16 |
| Inventario | `servicios\inventario` | products 85,4 %, reservations 84,8 %, stock 84,9 % | products 98,8 %, reservations 85,3 %, stock 89,1 % | 100 % | 107 |
| Transferencias | `servicios\transferencias` | 86,9 % | 83,3 % | adaptador de Rumbo 82,5 % | 60 |

Tiempo Real, el Asistente y el servidor MCP no tienen capas, porque no tienen base ni reglas de negocio propias. Su lógica está en un paquete cada uno, y se ve con `go test ./... -cover`: `events` 97,4 %, `chat` 86,9 %, `model` 84,6 %, `tools` 87,9 % y, en el MCP, `tools` 98,4 %.

Los tests que pasan son los unitarios. Los de integración y contrato, sin sus variables, se saltean.

El total de varias carpetas juntas, el porcentaje de cada función y el código pintado en verde (lo que recorren los tests) y rojo (lo que no) salen de un archivo que arma `-coverprofile`:

```powershell
go test ./services/... ./controllers/... ./utils/... -coverprofile=cobertura
go tool cover -func=cobertura
go tool cover -html=cobertura
Remove-Item cobertura
```

`-func` lista cada función con su porcentaje y termina con el total, y `-html` abre el código en el navegador. El archivo va sin extensión: en PowerShell 5.1, `-coverprofile=cobertura.out` sin comillas no crea el archivo. Al terminar se borra, así no queda en el repositorio.

### Integración

Necesitan el sistema levantado con `docker compose up -d`. Usan los puertos que las bases exponen solo en `127.0.0.1`. Primero se arman las cuatro variables con los usuarios y las claves del `.env`:

```powershell
$envs = @{}; Get-Content .\.env | Where-Object { $_ -match '^(INVENTARIO_DB|USUARIOS_DB|SUCURSALES_DB|MONGO)_(USER|PASSWORD)=' } | ForEach-Object { $k, $v = $_ -split '=', 2; $envs[$k] = $v }
$env:INVENTARIO_TEST_DSN = "$($envs.INVENTARIO_DB_USER):$($envs.INVENTARIO_DB_PASSWORD)@tcp(127.0.0.1:3308)/inventario?parseTime=true"
$env:USUARIOS_TEST_DSN = "$($envs.USUARIOS_DB_USER):$($envs.USUARIOS_DB_PASSWORD)@tcp(127.0.0.1:3310)/usuarios?parseTime=true"
$env:SUCURSALES_TEST_DSN = "$($envs.SUCURSALES_DB_USER):$($envs.SUCURSALES_DB_PASSWORD)@tcp(127.0.0.1:3311)/sucursales?parseTime=true"
$env:TRANSFERENCIAS_TEST_MONGO_URI = "mongodb://$([uri]::EscapeDataString($envs.MONGO_USER)):$([uri]::EscapeDataString($envs.MONGO_PASSWORD))@127.0.0.1:27017"
```

Y después, en la misma terminal:

```powershell
cd servicios\inventario;     go test ./services/reservations/ -run Integracion -v; cd ..\..
cd servicios\usuarios;       go test ./services/users/ -run Integracion -v; cd ..\..
cd servicios\sucursales;     go test ./services/branches/ -run Integracion -v; cd ..\..
cd servicios\transferencias; go test ./adaptadores/mongo/ -run Integracion -v; cd ..\..
```

Cada test crea sus propios datos y los borra al terminar, así que no cambian los datos de prueba del sistema.

### Contrato de Rumbo

Solo hace consultas, así que no ocupa lugar en las franjas que comparten todos los grupos. Si Rumbo tarda en responder el primer pedido, el test espera hasta 90 segundos antes de fallar.

```powershell
cd servicios\transferencias
Get-Content ..\..\.env | Where-Object { $_ -match '^RUMBO_' } | ForEach-Object { $k, $v = $_ -split '=', 2; Set-Item "env:$k" $v }
go test ./adaptadores/rumbo/ -run TestContrato -v
```

`-run` busca el texto en cualquier parte del nombre. Con `-run Contrato` también correría `TestTraducir_EjemplosDelContrato`, que es unitario; con `-run TestContrato` corren solo los 5 de contrato.

Las revisiones que usan estos tests también se pueden ver detectando cambios, sin internet, con `go test ./adaptadores/rumbo/ -run Revision -v` ([más abajo](#el-test-de-contrato-y-cómo-sabemos-que-detecta-un-cambio)).

Las variables quedan puestas en esa terminal. Para volver a correr solo los unitarios, se abre otra.

### Frontend

```powershell
cd frontend
npm install
npm run test:run
```

### Contar los tests

Para comprobar que los números de este documento siguen siendo los del código:

```powershell
(Get-ChildItem gateway, servicios -Recurse -Filter *_test.go | Select-String -Pattern '^func Test').Count
```

## Cada regla de negocio y su test

Las reglas son las de [SPEC.md](../SPEC.md), sección 6. Los tests que empiezan con `TestIntegracion` corren contra la base real; los demás son unitarios.

| # | Regla | Tests |
|---|---|---|
| 1 | Un solo rol; el admin y el vendedor tienen una sucursal | `TestCreateUser_SellerNeedsBranch`, `TestUpdateUser_DirectorWithBranch`, `TestIntegracion_CambiarRolYBorrar` |
| 2 | El stock nunca es negativo y lo reservado no supera el total | `TestAdjust_ExitBelowZero`, `TestAdjust_ExitOverReserved`, `TestReserve_InsufficientStock`, `TestIntegracion_ReservasAlMismoTiempo` |
| 3 | Todo cambio en el total genera un movimiento | `TestAdjust_EntryCreatesRowAndMovement`, `TestConfirm_MovesStock` |
| 4 | Ajustes solo del director o del admin en su sucursal, con motivo, sin bajar de lo reservado | `TestAdjust_NotAllowed`, `TestAdjust_MissingReason`, `TestAdjust_ExitOverReserved`, `TestRoleRequired_VendedorNoAjustaStock`, `TestAdjust_NotAllowed_Returns403` |
| 5 | Origen y destino distintos y existentes, cantidad mayor a 0 | `TestCrear_PedidosInvalidos`, `TestReserve_SameBranch` |
| 6 | No se transfiere más que el disponible | `TestCrear_SinStock`, `TestReserve_InsufficientStock`, `TestIntegracion_ReservasAlMismoTiempo` |
| 7 | La hora de llegada tiene que ser futura | `TestCrear_PedidosInvalidos` |
| 8 | Al crear, se reserva en el origen | `TestCrear_Reservada`, `TestReserve_Success` |
| 9 | Se reserva la franja de la hora pedida, o la primera con lugar; sin lugar en 30 días, `RECHAZADA` | `TestEnviarPendientes_FranjaDeLaHoraPedida`, `TestEnviarPendientes_ReservaLaPrimeraFranja`, `TestEnviarPendientes_FranjaLlena`, `TestEnviarPendientes_BuscaEnLosDiasSiguientes`, `TestEnviarPendientes_SinLugarEn30Dias` |
| 10 | Al llegar, se resta del origen y se suma al destino en un solo paso | `TestConfirm_MovesStock`, `TestConfirm_SameEventTwice` |
| 11 | Rechazada, cancelada o no realizada libera la reserva | `TestCambios_NoRealizada`, `TestEnviarPendientes_RumboRechazaElPedido`, `TestReleaseByEvent_Success`, `TestIntegracion_LiberarDevuelveLasUnidades` |
| 12 | Se cancela mientras no esté en curso | `TestCancelar_AntesDeReservar`, `TestCancelar_Programada`, `TestCancelar_EnCurso` |
| 13 | Sin poder mandarla a Rumbo en 24 horas, `RECHAZADA` | `TestEnviarPendientes_VenceA24Horas` |
| 14 | Stock bajo con 5 disponibles o menos | `TestGetBranchStock_LowStockOnly` |
| 15 | El otro grupo solo usa el contrato, con su API key | `TestAPIKey_MissingOrWrong`, `TestAPIKey_Correct`, `TestDecrease_MoreThanAvailable`, `TestIncrease_CreatesRow` |
| 16 | Vendedor y admin solo crean y cancelan transferencias de su sucursal | `TestCrear_SinPermiso`, `TestCancelar_SinPermiso` |
| 17 | Quién da de alta a quién; nadie se borra a sí mismo | `TestCreateUser_AdminCreatesSellerOfOwnBranch`, `TestCreateUser_AdminCannotCreateAdmin`, `TestCreateUser_AdminCannotCreateInOtherBranch`, `TestDeleteUser_Self`, `TestIntegracion_EmailRepetidoAlMismoTiempo` |
| 18 | El rol y la sucursal van en el token | `TestLogin_Success`, `TestGenerateJWT_Datos`, `TestRoleRequired_RolPermitido` |

Que solo el director pueda cambiar el rol de un usuario, borrarlo o dar de alta sucursales y productos lo controla el gateway por rol, antes de llegar al servicio. Los tests de `jwt_middleware_test.go` prueban ese control: sin token, con un token vencido, firmado con otra clave o sin firma responde `401`, y con un rol que no está en la lista, `403`. Qué roles tiene cada ruta está en el `main.go` del gateway, y eso lo probamos con el sistema levantado ([validacion.md](validacion.md), secciones 1 y 13).

## Objetivo de cobertura

Nos pusimos como objetivo **80 % o más** de cobertura con los tests unitarios en los paquetes con lógica:
- en los servicios en capas, `services` (las reglas), `controllers` (que cada error dé el código y el cuerpo correctos) y `utils` (validaciones, token y hash);
- en Transferencias, `aplicacion`, `adaptadores/http` y el adaptador de Rumbo;
- en el gateway, el control de token, rol y tráfico;
- la lógica de Tiempo Real, el Asistente y el servidor MCP.

Todos lo cumplen; los números de cada uno están en la tabla de [Cobertura](#cobertura).

No lo pedimos para los `main.go`, los repositorios de MySQL y MongoDB ni la conexión a RabbitMQ: no tienen reglas, solo hablan con la infraestructura. Mockearlos para subir el número probaría el mock y no la base, así que esos los cubren los tests de integración y las pruebas con el sistema levantado.

El paquete `dominio` de Transferencias aparece con 0 % porque Go cuenta la cobertura de cada paquete solo con sus propios tests. Sus reglas se ejecutan desde los tests de `aplicacion`, y medido desde ahí (`go test ./aplicacion/ "-coverpkg=./dominio"`, con las comillas en PowerShell) da 95,7 %.

Si se mide el servicio entero, contando el código de arranque y los repositorios, da menos. Ese número junta lo que tiene reglas con lo que no, por eso no lo usamos como objetivo.

## Los tests de integración

Un unitario le pasa al service un repositorio en memoria, que no tiene bloqueos, transacciones ni índices. Lo que depende de eso solo se puede probar contra la base de verdad, y para eso están estos 12.

### Dónde están

| Servicio | Archivo | Base | Tests | Comando, desde la carpeta del servicio |
|---|---|---|---|---|
| Inventario | `servicios/inventario/services/reservations/reservations_integration_test.go` | MySQL de Inventario | 3 | `go test ./services/reservations/ -run Integracion -v` |
| Usuarios | `servicios/usuarios/services/users/users_integration_test.go` | MySQL de Usuarios | 3 | `go test ./services/users/ -run Integracion -v` |
| Sucursales | `servicios/sucursales/services/branches/branches_integration_test.go` | MySQL de Sucursales | 2 | `go test ./services/branches/ -run Integracion -v` |
| Transferencias | `servicios/transferencias/adaptadores/mongo/repositorio_integracion_test.go` | MongoDB | 4 | `go test ./adaptadores/mongo/ -run Integracion -v` |

Antes hay que cargar las variables, como dice [Integración](#integración) en "Cómo correrlos".

### Cómo está armado cada uno

Tomamos de ejemplo el de Inventario. Una función, `conMySQL`, prepara todo:
1. Lee `INVENTARIO_TEST_DSN`. Si no está, el test se saltea con `t.Skip` y dice qué le falta.
2. Se conecta con GORM al MySQL del sistema levantado.
3. Crea sus propios datos: un producto nuevo con 10 unidades en la sucursal 900, que no existe en los datos de prueba.
4. Deja anotado con `t.Cleanup` que al terminar se borren la reserva, el stock y el producto. Se ejecuta siempre, aunque el test falle, así no queda nada en la base.
5. Arma el service con el repositorio de MySQL (`StockChangesMySQL`) en lugar del mock. El service es el mismo código que en los unitarios; solo cambia lo que le pasamos.

Los de Usuarios y Sucursales usan nombres y emails que empiezan con "integracion" o "Integración" y los borran al terminar. Transferencias usa una base aparte, `transferencias_test`, porque en la del sistema los procesos de fondo tomarían las transferencias de prueba y las mandarían a Rumbo.

### Qué prueba cada uno

| Test | Escenario y datos | Resultado esperado | Lo que un mock no puede probar |
|---|---|---|---|
| `TestIntegracion_ReservasAlMismoTiempo` (Inventario) | Un producto con 10 unidades; 20 reservas de 1 unidad al mismo tiempo, cada una en su goroutine | Se reservan exactamente 10, las otras 10 fallan por falta de stock y no por otro error, el reservado queda en 10 y hay 10 reservas activas | El `SELECT ... FOR UPDATE` y los deadlocks de MySQL |
| `TestIntegracion_MismaReservaDosVeces` (Inventario) | La reserva de la misma transferencia mandada dos veces a la vez, como un pedido y su reintento | Las dos responden bien, quedan 3 unidades reservadas y no 6, y hay una sola reserva | Dos transacciones reales que se cruzan |
| `TestIntegracion_LiberarDevuelveLasUnidades` (Inventario) | Reservar 4, liberar y volver a reservar la misma transferencia | El disponible vuelve a lo que era, y la segunda reserva se rechaza porque ya se había liberado | Que la transacción guarde el stock y la reserva juntos |
| `TestIntegracion_AltaYLogin` (Usuarios) | Un vendedor nuevo con el email `integracion-vendedor@prueba.local` | La contraseña queda como hash de bcrypt, el login con ella da un token y con otra se rechaza | Lo que queda guardado en la columna de la contraseña |
| `TestIntegracion_EmailRepetidoAlMismoTiempo` (Usuarios) | 5 altas con el mismo email al mismo tiempo | Queda un solo usuario. Dos altas pueden pasar el control del service a la vez; la que llega segunda la frena el índice único de MySQL | El índice único |
| `TestIntegracion_CambiarRolYBorrar` (Usuarios) | Un admin de la sucursal 1 que pasa a director y después se borra | La sucursal queda en `NULL` en la base, deja de aparecer en la lista de la sucursal 1 y, una vez borrado, no está más | Cómo guarda GORM un campo que pasa a vacío |
| `TestIntegracion_AltaYModificacion` (Sucursales) | Una sucursal "Integración Río Cuarto" con espacios de más | Se guarda sin los espacios y con las tildes bien, y al modificarla cambia la misma fila | El juego de caracteres de la base |
| `TestIntegracion_ModificarUnaQueNoExiste` (Sucursales) | Modificar un id que no existe | Responde "no existe" y no la crea | `Save` de GORM inserta la fila si no la encuentra; lo evita el control del service |
| `TestIntegracion_GuardarYObtener` (Transferencias) | Una transferencia con todos sus campos, que después pasa a `CANCELADA` | Vuelve igual de MongoDB y guardarla de nuevo reemplaza el mismo documento, con el estado y el historial juntos | Cómo se guarda cada campo en el documento |
| `TestIntegracion_ListarFiltraYOrdena` (Transferencias) | 4 transferencias entre las sucursales 1, 2 y 3, con distintos estados | Filtra por sucursal de origen o destino y por estado, trae las más nuevas primero y pagina | Las consultas de MongoDB |
| `TestIntegracion_PendientesDeEnvio` (Transferencias) | 6 transferencias: 4 con algo por mandar y 2 sin nada | Los procesos de fondo toman solo las 4, de la más vieja a la más nueva | La consulta que usan los procesos de fondo |
| `TestIntegracion_UltimaConsulta` (Transferencias) | Guardar dos veces hasta dónde se leyeron los cambios de Rumbo | Empieza en cero y devuelve la última | Que la fecha se guarde y se lea igual |

### El deadlock que encontró

Al principio, `Reserve` buscaba con `FOR UPDATE` si la transferencia ya tenía reserva, y después bloqueaba la fila de stock. Buscar con `FOR UPDATE` una reserva que todavía no existe hace que MySQL bloquee el lugar donde se va a insertar. Con dos reservas al mismo tiempo, cada una tenía bloqueado su lugar y esperaba el stock que tenía la otra: un deadlock, y MySQL cancelaba una.

`TestIntegracion_ReservasAlMismoTiempo` lo mostró: de 20 reservas se guardó una sola y las otras 19 fallaron con `Error 1213: Deadlock found`. Cada una habría sido una transferencia `FALLIDA` aunque había stock. Los unitarios no podían verlo, porque el mock no tiene bloqueos.

Lo arreglamos dando vuelta el orden: primero se bloquea el stock y después se busca la reserva, así las reservas del mismo producto hacen fila desde el primer paso. Además, si MySQL cancela una transacción por un deadlock, la repetimos hasta 3 veces ([ADR-004](adr/ADR-004-consistencia-y-concurrencia.md)).

## El test de contrato y cómo sabemos que detecta un cambio

Están en `servicios/transferencias/adaptadores/rumbo/contrato_test.go` y le preguntan al Rumbo real. Solo hacen consultas, así no ocupan lugar en las franjas que comparten todos los grupos.

| Test | Qué revisa del Rumbo real |
|---|---|
| `TestContrato_Token` | Que el login dé un token con su vencimiento |
| `TestContrato_CredencialesIncorrectas` | Que con credenciales equivocadas responda `401` |
| `TestContrato_Disponibilidad` | Que las franjas traigan `inicio`, `fin` y `disponible`, con sus tipos |
| `TestContrato_ListaDeTraslados` | Que los traslados traigan los campos obligatorios y estados que sabemos traducir |
| `TestContrato_TrasladoQueNoExiste` | Que un traslado que no existe dé `404` |

Para demostrar que esas revisiones detectan un cambio incompatible, `contrato_cambios_test.go` las corre contra un Rumbo falso. Con la respuesta del contrato no encuentran nada (`TestRevision_RespuestaCorrecta`). Después, `TestRevision_DetectaCambiosIncompatibles` cambia una cosa por vez, y en cada caso las revisiones fallan con un mensaje que dice qué cambió:
- la franja ya no trae `disponible`;
- `disponible` pasa a ser texto;
- el inicio llega sin zona horaria;
- `franjas` cambia de nombre;
- aparece un estado nuevo;
- un traslado ya no trae `actualizado_en`;
- `total` pasa a ser texto.

Estos dos son unitarios: corren siempre, sin internet.

## Qué cubre cada módulo

| Módulo | Tests | Qué prueban |
|---|---|---|
| gateway | 19 | El control de token y rol (sin token, vencido, firmado con otra clave o sin firma da `401`; un rol que no corresponde da `403`); que un MySQL de logs colgado no frene los pedidos; que un servicio caído responda `503` y un navegador que se va no cuente como error; que el proxy de tiempo real pase cada mensaje y corte cuando vence el token; el control de tráfico por IP, que no le crea a los encabezados del cliente y sí al NGINX del frontend |
| usuarios | 40 (3 de integración) | Login; alta según el rol; listar, modificar y borrar; que con Memcached caído siga respondiendo desde MySQL; el hash bcrypt y el token; los códigos del controller (`401` igual para clave incorrecta y email inexistente, `403`, `409` con email repetido) y que nunca devuelva la contraseña ni el hash |
| sucursales | 18 (2 de integración) | Alta, consulta y modificación; que con Memcached caído siga respondiendo desde MySQL; los códigos del controller y que un error de MySQL responda `500` sin el detalle interno; la lectura del id de la URL |
| inventario | 110 (3 de integración) | Los códigos de los tres controllers (`403` al ajustar sin permiso, `409` sin stock, `502` con Solr caído, `503` con Sucursales caído, `500` sin el detalle interno si MySQL no responde); las consultas de stock y el aumento del grupo consumidor; la lectura del id y de la paginación; reservar, liberar y confirmar; que cada cambio publique el evento una sola vez; ajustes y movimientos; stock bajo; el contrato publicado para el otro grupo con su API key; la búsqueda y el indexador de Solr; los eventos de RabbitMQ (repetidos, ilegibles a la cola de errores) |
| transferencias | 69 (4 de integración y 5 de contrato) | El adaptador HTTP con el `Servicio` real (`201` también con `SIN_STOCK`, `403`, `404`, `409` al cancelar dos veces, `503` con Sucursales caído); crear y cancelar con sus permisos; elegir la franja de Rumbo; seguir los cambios de Rumbo sin volver atrás; los eventos que no salieron con RabbitMQ caído se publican al volver; el adaptador contra un Rumbo falso (token vencido, `429`, reintentos, errores que no se reintentan, circuit breaker, traducción de estados); que el contrato detecta cambios; el repositorio de MongoDB |
| tiempo-real | 6 | Que el aviso llegue a todos los navegadores, que uno lento no frene a los demás y que se cierre bien cuando el navegador se va |
| asistente | 17 | El ciclo con un modelo falso: límite de vueltas, que nunca devuelva una respuesta vacía, que no cree una transferencia sin la confirmación del usuario, que no muestre la tarjeta si el producto o la sucursal no existen, y que el token nunca llegue al modelo |
| mcp | 10 | Que estén las 9 herramientas, que cada una llame a la ruta correcta del gateway, que sin token no llame a nada, que pase los errores del sistema y que el token no quede en los logs |
| frontend | 16 | La tarjeta de confirmación del chat; las rutas por rol; leer el token; la conexión de tiempo real, que se cierra cuando la pestaña pasa a segundo plano |

## Los tests que más importan

**`TestIntegracion_ReservasAlMismoTiempo`** (Inventario). Encontró el deadlock que cuenta [ADR-004](adr/ADR-004-consistencia-y-concurrencia.md): con el orden viejo, de 20 reservas al mismo tiempo se guardaba una sola. Los unitarios no podían verlo porque el repositorio en memoria no tiene bloqueos ni transacciones.

**`TestReserve_Idempotent`, `TestConfirm_SameEventTwice`, `TestConfirmByEvent_RepeatedPublishesOnce`** (Inventario). Si RabbitMQ entrega dos veces el mismo evento, el stock se mueve una sola vez y el aviso sale una sola vez.

**`TestProcess_Unreadable`, `TestDiscard_OtherErrors`** (Inventario). Un mensaje que no se puede leer va a la cola de errores en lugar de trabar la cola.

**`TestCancelar_SinRabbitMQ_SePublicaAlVolver`** (Transferencias). Con RabbitMQ caído, la cancelación se guarda con la marca de eventos por publicar, y el proceso de fondo los publica cuando RabbitMQ vuelve ([ADR-010](adr/ADR-010-resiliencia.md)).

**`TestCircuitBreaker`, `TestPedir_ErrorDelPedidoNoSeReintenta`** (Transferencias). Después de varios errores seguidos de Rumbo se deja de llamarlo por un rato, y un error del pedido (un `4xx`) no se reintenta porque daría lo mismo ([ADR-009](adr/ADR-009-consumo-de-rumbo.md)).

**`TestRevision_DetectaCambiosIncompatibles`** (Transferencias). Demuestra que el test de contrato falla si Rumbo cambia lo que usamos.

**`TestIntegracion_EmailRepetidoAlMismoTiempo`** (Usuarios). El control del service no alcanza con dos altas a la vez; lo que garantiza un email único es el índice de la base.

**`TestRoleRequired_VendedorNoAjustaStock`, `TestAuthRequired_TokenInvalido`** (gateway). Un vendedor con un token válido recibe `403` en la ruta de ajustes, y un token vencido, firmado con otra clave o sin firma no pasa (`401`).

**`TestAdjust_NotAllowed_Returns403`** (Inventario). El gateway deja pasar al admin de sucursal, pero no sabe de qué sucursal es el stock que ajusta. Lo controla Inventario con los headers que le pone el gateway: el admin de otra sucursal recibe `403` y el stock no cambia. Inventario confía en esos headers, por eso los ajustes existen solo detrás del gateway.

**`TestRateLimit_IgnoraLosEncabezadosDelCliente`** (gateway). Cambiar `X-Forwarded-For` en cada pedido no saltea el control de tráfico.

**`TestChat_TransferenciaPideConfirmacion`, `TestChat_LoQueVeElModelo`** (Asistente). El modelo nunca crea una transferencia por su cuenta, y lo que le llega no incluye el token del usuario.

## Otras pruebas, con el sistema levantado

| Prueba | Dónde | Qué muestra |
|---|---|---|
| Carga | [`pruebas/carga`](../pruebas/carga/main.go), [ADR-013](adr/ADR-013-capacidad-y-costos.md) y [más abajo](#carga) | Pedidos por segundo, p95 y errores con distintas cantidades de workers. El límite fueron las conexiones al MySQL de Inventario |
| Caché con y sin | [`pruebas/cache/demo.ps1`](../pruebas/cache/demo.ps1), [validacion.md](validacion.md), sección 17, y [más abajo](#caché-con-y-sin) | La misma consulta con la caché apagada y prendida, con la diferencia en Grafana |
| Balanceo y caída de una instancia | [validacion.md](validacion.md), sección 6, y [más abajo](#balanceo) | Con `inventario1` apagada siguen respondiendo todos los pedidos |
| Caídas controladas | [POSTMORTEM.md](POSTMORTEM.md) | Inventario, RabbitMQ y Rumbo caídos, con impacto, línea temporal y alertas |
| Qué pasa si se cae cada dependencia | [README](../README.md), "Cómo probarlo" | Qué apagar y qué tiene que pasar en cada caso |
| Pantallas por rol | [validacion.md](validacion.md), sección 18 | Qué ve cada rol en el frontend |

### Balanceo

Desde la raíz del repo, en PowerShell. Primero el token, con el usuario y la contraseña del frontend:

```powershell
$email = Read-Host "Email"; $pass = Read-Host "Contraseña"
$login = Invoke-RestMethod -Method Post -Uri http://localhost:8080/api/auth/login -ContentType "application/json" -Body (@{ email = $email; password = $pass } | ConvertTo-Json)
$auth = @{ Authorization = "Bearer $($login.token)" }
```

El token dura una hora y queda solo en esa terminal. Si las consultas dan `401` "token no provisto", falta este paso.

Después, 40 consultas de stock en 20 segundos y a qué instancia fue cada una:

```powershell
1..40 | % { Invoke-WebRequest -UseBasicParsing http://localhost:8080/api/branches/1/stock -Headers $auth | Out-Null; Start-Sleep -Milliseconds 500 }
docker compose logs nginx --tail 10 --no-log-prefix
```

En el log, `instancia=` va alternando entre las dos (round robin), y en Grafana el panel "Pedidos por segundo en cada instancia de Inventario" muestra las dos líneas a la misma altura. Las mandamos espaciadas porque Prometheus lee el total cada 5 segundos y dibuja cuánto subió: si una instancia atiende una ruta por primera vez y todo llega en un segundo, no tiene un valor anterior contra el cual restar y la dibuja en 0.

Para ver que sigue andando con una instancia caída: `docker compose stop inventario1`, repetir las consultas (todas `200`, todas a la otra instancia) y `docker compose start inventario1`. A los 30 segundos NGINX vuelve a repartir.

### Carga

Todos los pedidos salen de la misma IP, así que primero apagamos el control de tráfico del gateway (300 por minuto por IP); si no, casi todo da `429`. Con el token del paso del balanceo:

```powershell
$env:RATE_LIMIT_PER_MINUTE = "0"
docker compose up -d --no-build --force-recreate --no-deps gateway
$env:TOKEN = $login.token
cd pruebas\carga
go run . -workers 10,25,50,75,100,200 -duracion 20s
cd ..\..
```

Tarda unos dos minutos y medio. Al final muestra una tabla con una fila por cantidad de workers, si cada una cumple el objetivo (p95 menor a 500 ms y menos del 1 % de errores) y la capacidad. Los números cambian entre corridas, porque el generador comparte la CPU con el sistema; los resultados y el análisis están en [ADR-013](adr/ADR-013-capacidad-y-costos.md).

Al terminar, el gateway vuelve a tener el control de tráfico:

```powershell
Remove-Item Env:RATE_LIMIT_PER_MINUTE
docker compose up -d --no-build --force-recreate --no-deps gateway
```

### Caché con y sin

Desde la raíz del repo:

```powershell
powershell -ExecutionPolicy Bypass -File pruebas\cache\demo.ps1 -Duracion 60
```

Pide el email y la contraseña. Hace dos fases de un minuto, mandando un pedido por vez a `/api/branches/1`: primero recrea Sucursales y Usuarios con `CACHE_ENABLED=false` y después con la caché prendida. Mientras corre, el gateway queda sin control de tráfico, y al terminar (o con Ctrl+C) todo vuelve a lo que dice el `.env`. Tarda unos tres minutos.

En Grafana, en "Duración media y p95 por servicio y ruta", hay que mirar las líneas `media sucursales /api/branches/:branchId` y `p95 sucursales /api/branches/:branchId`, que son el tiempo adentro del servicio. La fase sin caché es la primera y la con caché la segunda: entre las dos hay un corte de unos segundos, mientras se recrean los servicios, y después de ese corte las líneas de sucursales bajan. Las del gateway casi no cambian, porque el gateway y la red de Docker suman más tiempo que la consulta.

Al final el script muestra el promedio y el p95 de cada fase, medidos adentro de Sucursales. Con caché tienen que dar más bajos ([ADR-007](adr/ADR-007-cache.md)).

## Lo que no cubren

- Los `main.go` no tienen tests: ahí se arma todo y se decide qué roles tiene cada ruta del gateway. Que cada ruta tenga los roles correctos lo probamos con el sistema levantado ([validacion.md](validacion.md), secciones 1 a 3 y 13).
- Los tests de controllers prueban los códigos y los cuerpos de error, no todas las rutas: las consultas que solo devuelven datos las cubren los tests del service y las pruebas con el sistema levantado.
- La caché real de Memcached no tiene test de integración, porque Memcached no expone su puerto fuera de Docker. Que el servicio siga andando sin ella lo prueba un unitario, y la caché con y sin se mide con el script de `pruebas/cache`.
- El contrato de Rumbo se prueba contra el Rumbo real, así que esos 5 tests solo pasan con Rumbo andando.
