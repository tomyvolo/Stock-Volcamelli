# Muestra en vivo cuánto tarda una consulta con caché y sin caché (ADR-007).
#
# Con el sistema levantado, desde la raíz del repo y en PowerShell:
#
#   powershell -ExecutionPolicy Bypass -File pruebas\cache\demo.ps1
#   powershell -ExecutionPolicy Bypass -File pruebas\cache\demo.ps1 -Ruta "/api/users?branchId=1" -Duracion 60
#
# Por defecto mide /api/branches/1 durante 2 minutos por fase. Pide el email y la contraseña de un usuario. Hace dos
# fases: primero con CACHE_ENABLED=false y después con la caché prendida, recreando solo Sucursales y Usuarios. En
# cada una el generador de pruebas/carga manda un pedido por vez. Mientras corre, en Grafana (http://localhost:3000)
# se ve en el panel "Duración media y p95 por servicio y ruta". Al final muestra el promedio y el p95 que midió el
# servicio en cada fase, con el histograma de su /metrics. Durante la demo el gateway queda sin límite de pedidos;
# al terminar, o si se corta con Ctrl+C, todo vuelve a lo que dice el .env.
param(
    [string]$Ruta = "/api/branches/1",
    [int]$Duracion = 120,
    [string]$Email = $env:EMAIL,
    [string]$Clave = $env:CLAVE
)

$numeros = [Globalization.CultureInfo]::InvariantCulture

if ($Ruta -eq "/api/branches") { $servicio = "sucursales"; $puerto = 8083; $rutaGin = "/api/branches" }
elseif ($Ruta -like "/api/branches/*") { $servicio = "sucursales"; $puerto = 8083; $rutaGin = "/api/branches/:branchId" }
elseif ($Ruta -like "/api/users*") { $servicio = "usuarios"; $puerto = 8081; $rutaGin = "/api/users" }
else { Write-Host "La ruta tiene que ser /api/branches, /api/branches/<id> o /api/users?branchId=<id>"; exit 1 }

Set-Location (Join-Path $PSScriptRoot "..\..")

if (-not $Email) { $Email = Read-Host "Email" }
if (-not $Clave) {
    $segura = Read-Host "Contraseña" -AsSecureString
    $Clave = [Runtime.InteropServices.Marshal]::PtrToStringAuto([Runtime.InteropServices.Marshal]::SecureStringToBSTR($segura))
}
$cuerpo = [Text.Encoding]::UTF8.GetBytes((@{ email = $Email; password = $Clave } | ConvertTo-Json))
try {
    $login = Invoke-RestMethod -Method Post -Uri "http://localhost:8080/api/auth/login" -ContentType "application/json" -Body $cuerpo
} catch {
    Write-Host "No se pudo iniciar sesión: revisá el email, la contraseña y que el sistema esté levantado."
    exit 1
}
$env:TOKEN = $login.token

function Wait-ServicioSano([string]$nombre) {
    for ($i = 0; $i -lt 60; $i++) {
        $id = docker compose ps -q $nombre
        if ($id) {
            $estado = docker inspect -f "{{.State.Health.Status}}" $id
            if ($estado -eq "healthy") { return }
        }
        Start-Sleep -Seconds 2
    }
    Write-Host "AVISO: $nombre no quedó sano"
}

# La suma, la cantidad y los rangos ("le") del histograma de la ruta, solo de las respuestas 200.
function Get-Histograma {
    $h = @{ suma = 0.0; cantidad = 0.0; rangos = @{}; orden = New-Object System.Collections.ArrayList }
    foreach ($linea in (docker compose exec -T $servicio wget -qO- "http://localhost:$puerto/metrics")) {
        if (-not $linea.Contains("route=`"$rutaGin`"") -or -not $linea.Contains("status=`"200`"")) { continue }
        $partes = $linea.Trim().Split(" ")
        $valor = [double]::Parse($partes[1], $numeros)
        if ($partes[0].StartsWith("request_duration_seconds_sum{")) { $h.suma = $valor }
        elseif ($partes[0].StartsWith("request_duration_seconds_count{")) { $h.cantidad = $valor }
        elseif ($partes[0].StartsWith("request_duration_seconds_bucket{")) {
            $le = [regex]::Match($partes[0], 'le="([^"]*)"').Groups[1].Value
            $h.rangos[$le] = $valor
            [void]$h.orden.Add($le)
        }
    }
    return $h
}

# Promedio y p95 de lo que pasó entre dos lecturas del histograma, igual que histogram_quantile de Prometheus.
function Measure-Fase($antes, $despues) {
    $total = $despues.cantidad - $antes.cantidad
    if ($total -le 0) { return "sin pedidos" }
    $objetivo = 0.95 * $total
    $previo = 0.0; $abajo = 0.0; $p95 = 0.0
    foreach ($le in $despues.orden) {
        $previoRango = 0.0
        if ($antes.rangos.ContainsKey($le)) { $previoRango = $antes.rangos[$le] }
        $acumulado = $despues.rangos[$le] - $previoRango
        if ($acumulado -ge $objetivo) {
            if ($le -eq "+Inf") { $p95 = $abajo }
            else { $p95 = $abajo + ([double]::Parse($le, $numeros) - $abajo) * ($objetivo - $previo) / ($acumulado - $previo) }
            break
        }
        $previo = $acumulado
        if ($le -ne "+Inf") { $abajo = [double]::Parse($le, $numeros) }
    }
    $promedio = ($despues.suma - $antes.suma) / $total * 1000
    return "{0} pedidos, promedio {1:N2} ms, p95 {2:N2} ms" -f $total, $promedio, ($p95 * 1000)
}

function Invoke-Generador([int]$segundos) {
    Push-Location pruebas\carga
    go run . -url "http://localhost:8080$Ruta" -workers 1 -duracion "$($segundos)s" | Out-Null
    Pop-Location
}

$resultado = [ordered]@{}
try {
    Write-Host "Gateway sin límite de pedidos durante la demo..."
    $env:RATE_LIMIT_PER_MINUTE = "0"
    docker compose up -d --no-build --no-deps gateway 2>&1 | Out-Null
    Wait-ServicioSano "gateway"

    foreach ($cache in @("false", "true")) {
        if ($cache -eq "false") { $nombre = "sin caché" } else { $nombre = "con caché" }
        Write-Host "== $($nombre): recreando Sucursales y Usuarios con CACHE_ENABLED=$cache..."
        $env:CACHE_ENABLED = $cache
        docker compose up -d --no-build --no-deps sucursales usuarios 2>&1 | Out-Null
        Wait-ServicioSano "sucursales"; Wait-ServicioSano "usuarios"
        Invoke-Generador 5  # calienta
        $antes = Get-Histograma
        Write-Host "   $Ruta, un pedido por vez durante $Duracion segundos (en Grafana se ve la línea de $servicio $rutaGin)"
        Invoke-Generador $Duracion
        $despues = Get-Histograma
        $resultado[$nombre] = Measure-Fase $antes $despues
        Write-Host "   adentro de $($servicio): $($resultado[$nombre])"
    }

    Write-Host ""
    Write-Host "Resultado para $Ruta, medido adentro de $($servicio):"
    foreach ($nombre in $resultado.Keys) { Write-Host "   $($nombre): $($resultado[$nombre])" }
} finally {
    Write-Host "Volviendo el gateway y la caché a lo que dice el .env..."
    Remove-Item Env:RATE_LIMIT_PER_MINUTE, Env:CACHE_ENABLED -ErrorAction SilentlyContinue
    docker compose up -d --no-build --no-deps gateway sucursales usuarios 2>&1 | Out-Null
    Wait-ServicioSano "gateway"; Wait-ServicioSano "sucursales"; Wait-ServicioSano "usuarios"
    Write-Host "Listo."
}
