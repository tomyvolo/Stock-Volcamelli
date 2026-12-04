// Package rumbo es el adaptador del Transporte para Rumbo, el servicio de traslados de otro grupo.
// Es el único lugar que conoce su contrato (docs/contracts/rumbo/traslados.yaml): si Rumbo
// cambia, solo se toca este paquete.
package rumbo

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"transferencias/puertos"
)

// Timeout es lo que esperamos cada respuesta de Rumbo (ADR-010).
const Timeout = 5 * time.Second

// Circuit breaker (ADR-010): después de fallasParaAbrir fallas seguidas no llamamos a Rumbo durante tiempoAbierto.
const (
	fallasParaAbrir = 5
	tiempoAbierto   = 30 * time.Second
)

// EsperasReintento son las esperas entre intentos cuando Rumbo no responde, corta la conexión o responde 5xx
// (ADR-010): hasta 3 intentos, esperando 1 segundo y después 2. Todas las llamadas a Rumbo salen de los
// procesos de fondo, así que el usuario no espera estos reintentos.
var EsperasReintento = []time.Duration{1 * time.Second, 2 * time.Second}

var (
	erroresRumbo = promauto.NewCounter(prometheus.CounterOpts{
		Name: "rumbo_errors_total",
		Help: "Llamadas a Rumbo que fallaron por timeout, error de red o 5xx.",
	})
	aperturasCircuito = promauto.NewCounter(prometheus.CounterOpts{
		Name: "rumbo_circuit_opens_total",
		Help: "Veces que se abrió el circuit breaker de Rumbo.",
	})
)

// Cliente implementa puertos.Transporte contra la API de Rumbo.
type Cliente struct {
	BaseURL      string
	ClientID     string
	ClientSecret string
	HTTP         *http.Client
	Registro     puertos.Registro
	// Esperas entre reintentos. Si está vacío se usan las de EsperasReintento; los tests ponen unas más cortas.
	Esperas []time.Duration

	mu         sync.Mutex
	token      string
	tokenVence time.Time

	// Estado del circuit breaker y del límite de pedidos.
	muCircuito   sync.Mutex
	fallas       int
	abiertoHasta time.Time
	esperarHasta time.Time // Rumbo respondió 429 y pidió esperar
}

// problema es el formato de error de Rumbo (Problem Details).
type problema struct {
	Title  string `json:"title"`
	Detail string `json:"detail"`
	Codigo string `json:"codigo"`
}

func (p problema) motivo() string {
	if p.Detail != "" {
		return p.Detail
	}
	return p.Title
}

// permitir dice si podemos llamar a Rumbo. Con el circuito abierto no lo llamamos. Pasados los 30 segundos
// queda medio abierto: solo dejamos pasar una llamada de prueba, que siempre es la consulta de cambios.
func (c *Cliente) permitir(esPrueba bool) error {
	c.muCircuito.Lock()
	defer c.muCircuito.Unlock()
	ahora := time.Now()
	if ahora.Before(c.esperarHasta) {
		return fmt.Errorf("%w: Rumbo pidió esperar hasta las %s", puertos.ErrNoDisponible, c.esperarHasta.Format("15:04:05"))
	}
	if c.fallas < fallasParaAbrir {
		return nil
	}
	if ahora.Before(c.abiertoHasta) || !esPrueba {
		return fmt.Errorf("%w: el circuit breaker de Rumbo está abierto", puertos.ErrNoDisponible)
	}
	// Medio abierto: mientras esta prueba no responde, las demás llamadas siguen sin pasar.
	c.abiertoHasta = ahora.Add(tiempoAbierto)
	return nil
}

// registrar anota cómo terminó una llamada. Una falla es un timeout, un error de red o un 5xx; los errores
// del pedido (4xx) no cuentan, porque Rumbo está andando.
func (c *Cliente) registrar(falla bool) {
	c.muCircuito.Lock()
	defer c.muCircuito.Unlock()
	if !falla {
		c.fallas = 0
		return
	}
	erroresRumbo.Inc()
	c.fallas++
	if c.fallas >= fallasParaAbrir {
		c.abiertoHasta = time.Now().Add(tiempoAbierto)
		aperturasCircuito.Inc()
		c.Registro.Escribir("", "warn", fmt.Sprintf("Rumbo falló %d veces seguidas: no lo llamamos por %v", c.fallas, tiempoAbierto))
	}
}

// esperar respeta el Retry-After de un 429. Si no viene, esperamos lo mismo que con el circuito abierto.
func (c *Cliente) esperar(retryAfter string) {
	segundos, err := strconv.Atoi(retryAfter)
	espera := time.Duration(segundos) * time.Second
	if err != nil || segundos <= 0 {
		espera = tiempoAbierto
	}
	c.muCircuito.Lock()
	c.esperarHasta = time.Now().Add(espera)
	c.muCircuito.Unlock()
}

// obtenerToken devuelve el token guardado o pide uno nuevo si falta poco para que venza. reintentable dice
// si el error fue de Rumbo (no respondió o respondió 5xx) y vale la pena volver a intentar.
func (c *Cliente) obtenerToken(renovar bool) (token string, reintentable bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !renovar && c.token != "" && time.Until(c.tokenVence) > time.Minute {
		return c.token, false, nil
	}

	cuerpo, _ := json.Marshal(map[string]string{"client_id": c.ClientID, "client_secret": c.ClientSecret})
	respuesta, err := c.HTTP.Post(c.BaseURL+"/auth/token", "application/json", bytes.NewReader(cuerpo))
	if err != nil {
		c.registrar(true)
		return "", true, fmt.Errorf("%w: token: %v", puertos.ErrNoDisponible, err)
	}
	defer respuesta.Body.Close()
	if respuesta.StatusCode != http.StatusOK {
		c.registrar(respuesta.StatusCode >= 500)
		return "", respuesta.StatusCode >= 500, fmt.Errorf("%w: Rumbo respondió %d al pedir el token", puertos.ErrNoDisponible, respuesta.StatusCode)
	}

	var nuevo struct {
		AccessToken      string `json:"access_token"`
		ExpiraEnSegundos int    `json:"expira_en_segundos"`
	}
	if err := json.NewDecoder(respuesta.Body).Decode(&nuevo); err != nil {
		return "", false, fmt.Errorf("%w: token ilegible: %v", puertos.ErrNoDisponible, err)
	}
	c.token = nuevo.AccessToken
	c.tokenVence = time.Now().Add(time.Duration(nuevo.ExpiraEnSegundos) * time.Second)
	return c.token, false, nil
}

// pedir manda un pedido a Rumbo y devuelve el cuerpo y el código. Si Rumbo no responde, corta la conexión o
// responde 5xx, reintenta con backoff: hasta 3 intentos, esperando 1 y 2 segundos (ADR-010). Es seguro porque
// las consultas no cambian nada y la reserva y la cancelación llevan Idempotency-Key: Rumbo no las aplica dos
// veces. Cada intento fallido cuenta para el circuit breaker, y con el circuito abierto se deja de reintentar.
// Si los intentos se acaban, devuelve ErrNoDisponible y el proceso de fondo vuelve a probar en su vuelta
// siguiente. Un 429 no se reintenta: se respeta el Retry-After. esPrueba marca la consulta de cambios, la única
// que pasa con el circuito medio abierto.
func (c *Cliente) pedir(metodo, ruta string, cuerpo any, claveIdempotencia string, esPrueba bool) ([]byte, int, error) {
	var datos []byte
	if cuerpo != nil {
		datos, _ = json.Marshal(cuerpo)
	}
	esperas := c.Esperas
	if len(esperas) == 0 {
		esperas = EsperasReintento
	}

	for intento := 0; ; intento++ {
		if err := c.permitir(esPrueba); err != nil {
			return nil, 0, err
		}
		leido, codigo, reintentable, err := c.intentar(metodo, ruta, datos, claveIdempotencia)
		if !reintentable || intento >= len(esperas) {
			return leido, codigo, err
		}
		c.Registro.Escribir("", "warn", fmt.Sprintf("Rumbo falló en %s %s (intento %d de %d), se reintenta en %v: %v",
			metodo, ruta, intento+1, len(esperas)+1, esperas[intento], err))
		time.Sleep(esperas[intento])
	}
}

// intentar hace un intento del pedido. Si Rumbo responde 401, pide un token nuevo y prueba una vez más.
// reintentable dice si falló Rumbo (no respondió o respondió 5xx), y no el pedido.
func (c *Cliente) intentar(metodo, ruta string, datos []byte, claveIdempotencia string) (leido []byte, codigo int, reintentable bool, err error) {
	for intento := 0; intento < 2; intento++ {
		token, reintentable, err := c.obtenerToken(intento > 0)
		if err != nil {
			return nil, 0, reintentable, err
		}
		pedido, err := http.NewRequest(metodo, c.BaseURL+ruta, bytes.NewReader(datos))
		if err != nil {
			return nil, 0, false, err
		}
		pedido.Header.Set("Authorization", "Bearer "+token)
		pedido.Header.Set("Content-Type", "application/json")
		if claveIdempotencia != "" {
			pedido.Header.Set("Idempotency-Key", claveIdempotencia)
		}

		respuesta, err := c.HTTP.Do(pedido)
		if err != nil {
			c.registrar(true)
			return nil, 0, true, fmt.Errorf("%w: %v", puertos.ErrNoDisponible, err)
		}
		var cuerpo bytes.Buffer
		cuerpo.ReadFrom(respuesta.Body)
		respuesta.Body.Close()

		switch {
		case respuesta.StatusCode == http.StatusUnauthorized:
			continue
		case respuesta.StatusCode == http.StatusTooManyRequests:
			c.esperar(respuesta.Header.Get("Retry-After"))
			return nil, respuesta.StatusCode, false, fmt.Errorf("%w: Rumbo respondió 429 (Retry-After %s)",
				puertos.ErrNoDisponible, respuesta.Header.Get("Retry-After"))
		case respuesta.StatusCode >= 500:
			// 502, 503 y 504: Rumbo no pudo procesarlo o está despertando. Se reintenta con la misma clave.
			c.registrar(true)
			return nil, respuesta.StatusCode, true, fmt.Errorf("%w: Rumbo respondió %d", puertos.ErrNoDisponible, respuesta.StatusCode)
		}
		c.registrar(false)
		return cuerpo.Bytes(), respuesta.StatusCode, false, nil
	}
	return nil, http.StatusUnauthorized, false, fmt.Errorf("%w: Rumbo rechazó el token nuevo", puertos.ErrNoDisponible)
}
