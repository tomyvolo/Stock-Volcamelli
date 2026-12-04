// Generador de carga para las pruebas de D13 (docs/adr/ADR-013-capacidad-y-costos.md).
// Manda pedidos GET al gateway con un worker pool durante un tiempo fijo. Se le pueden pasar varias
// cantidades de workers: corre una prueba por cada una, de menor a mayor, y al final muestra una tabla
// con pedidos por segundo, percentiles de duración y errores, si cada una cumple el objetivo y la capacidad.
//
// Uso:
//
//	TOKEN=<jwt> go run . -workers 10,25,50,100,200 -duracion 20s
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Objetivo de ADR-011: el 95 % de las consultas en menos de 500 ms y menos del 1 % de errores.
const (
	p95Objetivo     = 500 * time.Millisecond
	erroresObjetivo = 1.0
)

type resultado struct {
	status   int // 0 si no hubo respuesta (timeout o error de red)
	duracion time.Duration
}

// medicion es lo que dejó una prueba con una cantidad de workers.
type medicion struct {
	workers            int
	pedidos, errores   int
	porSegundo         float64
	p50, p95, p99, max time.Duration
	porStatus          map[int]int
}

func (m medicion) porcentajeErrores() float64 {
	return 100 * float64(m.errores) / float64(m.pedidos)
}

func (m medicion) cumple() bool {
	return m.pedidos > 0 && m.p95 < p95Objetivo && m.porcentajeErrores() < erroresObjetivo
}

func main() {
	url := flag.String("url", "http://localhost:8080/api/branches/1/stock", "ruta a consultar, siempre por el gateway")
	listaWorkers := flag.String("workers", "10", "cantidad de pedidos en paralelo; varias separadas por coma, por ejemplo 10,50,100")
	duracion := flag.Duration("duracion", 20*time.Second, "cuánto dura la prueba con cada cantidad de workers")
	timeout := flag.Duration("timeout", 2*time.Second, "timeout de cada pedido, igual al del gateway")
	flag.Parse()

	token := os.Getenv("TOKEN")
	if token == "" {
		fmt.Fprintln(os.Stderr, "falta la variable de entorno TOKEN (hacer login y copiar el token)")
		os.Exit(1)
	}
	cantidades, err := leerWorkers(*listaWorkers)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	var mediciones []medicion
	for _, workers := range cantidades {
		fmt.Printf("Corriendo con %d workers durante %v...\n", workers, *duracion)
		mediciones = append(mediciones, correr(*url, token, workers, *duracion, *timeout))
	}
	informar(*url, *duracion, mediciones)
}

// leerWorkers convierte "10,25,50" en [10 25 50], ordenado de menor a mayor.
func leerWorkers(lista string) ([]int, error) {
	var cantidades []int
	for _, parte := range strings.Split(lista, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(parte))
		if err != nil || n < 1 {
			return nil, fmt.Errorf("-workers tiene que ser una lista de números mayores a 0, separados por coma: %q", lista)
		}
		cantidades = append(cantidades, n)
	}
	sort.Ints(cantidades)
	return cantidades, nil
}

// correr manda pedidos con la cantidad de workers dada hasta que se termina el tiempo.
func correr(url, token string, workers int, duracion, timeout time.Duration) medicion {
	// Un solo cliente con suficientes conexiones abiertas para todos los workers.
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: workers}}

	pedidos := make(chan struct{})
	resultados := make(chan resultado, workers)

	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range pedidos {
				resultados <- hacerPedido(client, url, token, timeout)
			}
		}()
	}

	// Reparte pedidos hasta que se termina el tiempo; cada worker toma el siguiente cuando termina el suyo.
	inicio := time.Now()
	go func() {
		fin := time.After(duracion)
		for {
			select {
			case <-fin:
				close(pedidos)
				return
			case pedidos <- struct{}{}:
			}
		}
	}()
	go func() {
		wg.Wait()
		close(resultados)
	}()

	var duraciones []time.Duration
	porStatus := map[int]int{}
	for r := range resultados {
		duraciones = append(duraciones, r.duracion)
		porStatus[r.status]++
	}
	total := time.Since(inicio)
	client.CloseIdleConnections()

	m := medicion{workers: workers, pedidos: len(duraciones), porStatus: porStatus}
	if m.pedidos == 0 {
		return m
	}
	sort.Slice(duraciones, func(i, j int) bool { return duraciones[i] < duraciones[j] })
	percentil := func(p float64) time.Duration { return duraciones[int(float64(m.pedidos-1)*p)] }
	m.p50, m.p95, m.p99, m.max = percentil(0.50), percentil(0.95), percentil(0.99), duraciones[m.pedidos-1]
	m.porSegundo = float64(m.pedidos) / total.Seconds()
	for status, cantidad := range porStatus {
		if status < 200 || status >= 300 {
			m.errores += cantidad
		}
	}
	return m
}

func hacerPedido(client *http.Client, url, token string, timeout time.Duration) resultado {
	// Si un pedido se cuelga, el contexto lo corta y no frena la prueba.
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return resultado{}
	}
	req.Header.Set("Authorization", "Bearer "+token)

	inicio := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return resultado{duracion: time.Since(inicio)}
	}
	// Leemos el cuerpo entero para medir la respuesta completa y reusar la conexión.
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resultado{status: resp.StatusCode, duracion: time.Since(inicio)}
}

// informar muestra una fila por cantidad de workers, qué errores hubo y hasta dónde se cumple el objetivo.
func informar(url string, duracion time.Duration, mediciones []medicion) {
	fmt.Printf("\nPrueba de carga: %s, %v por corrida\n\n", url, duracion)
	fmt.Printf("%7s  %11s  %8s  %8s  %8s  %8s  %8s  %s\n", "Workers", "Pedidos/seg", "p50", "p95", "p99", "Máximo", "Errores", "Objetivo")
	for _, m := range mediciones {
		if m.pedidos == 0 {
			fmt.Printf("%7d  no se hizo ningún pedido\n", m.workers)
			continue
		}
		objetivo := "no cumple"
		if m.cumple() {
			objetivo = "cumple"
		}
		fmt.Printf("%7d  %11s  %8s  %8s  %8s  %8s  %8s  %s\n", m.workers, numero(m.porSegundo, 0),
			ms(m.p50), ms(m.p95), ms(m.p99), ms(m.max), numero(m.porcentajeErrores(), 2)+" %", objetivo)
	}

	// Los errores, por qué fueron: sin respuesta a tiempo o el código que respondió el sistema.
	var detalle []string
	for _, m := range mediciones {
		var partes []string
		for status, cantidad := range m.porStatus {
			switch {
			case status == 0:
				partes = append(partes, fmt.Sprintf("%d sin respuesta en el timeout", cantidad))
			case status < 200 || status >= 300:
				partes = append(partes, fmt.Sprintf("%d con código %d", cantidad, status))
			}
		}
		if len(partes) > 0 {
			sort.Strings(partes)
			detalle = append(detalle, fmt.Sprintf("  Con %d workers: %s", m.workers, strings.Join(partes, ", ")))
		}
	}
	if len(detalle) > 0 {
		fmt.Println("\nErrores:")
		fmt.Println(strings.Join(detalle, "\n"))
	}

	fmt.Printf("\nObjetivo: p95 menor a %d ms y menos del %s %% de errores (ADR-011).\n", p95Objetivo.Milliseconds(), numero(erroresObjetivo, 0))
	// La capacidad es la cantidad más alta antes de la primera que no cumple. Los pedidos por segundo varían
	// entre corridas, así que además mostramos el máximo que se atendió dentro del objetivo.
	var capacidad, maximo *medicion
	for i := range mediciones {
		if !mediciones[i].cumple() {
			break
		}
		capacidad = &mediciones[i]
		if maximo == nil || capacidad.porSegundo > maximo.porSegundo {
			maximo = capacidad
		}
	}
	if capacidad == nil {
		fmt.Println("Capacidad: ninguna de las cantidades probadas cumple el objetivo.")
		return
	}
	fmt.Printf("Capacidad: hasta %d workers.\n", capacidad.workers)
	fmt.Printf("Máximo dentro del objetivo: %s pedidos por segundo (con %d workers).\n", numero(maximo.porSegundo, 0), maximo.workers)
}

// ms muestra una duración en milisegundos con un decimal: sin carga las consultas tardan pocos milisegundos.
func ms(d time.Duration) string {
	return numero(float64(d.Microseconds())/1000, 1) + " ms"
}

// numero escribe el número con coma decimal.
func numero(valor float64, decimales int) string {
	return strings.Replace(strconv.FormatFloat(valor, 'f', decimales, 64), ".", ",", 1)
}
