package rumbo

// Tests de contrato contra el Rumbo real. Los de rumbo_test.go usan un servidor armado por nosotros, que
// responde como dice el contrato: prueban nuestro adaptador, pero si Rumbo cambia, siguen pasando. Estos le
// preguntan a Rumbo de verdad y comprueban que sus respuestas todavía traen lo que el adaptador usa
// (docs/contracts/rumbo/traslados.yaml). Si Rumbo hace un cambio incompatible, fallan.
//
// Solo hacen consultas: el token, la disponibilidad, la lista de traslados y un traslado que no existe. No
// reservan ni cancelan nada, así no ocupan lugar en las franjas, que comparten todos los grupos.
//
// Se corren desde servicios/transferencias con las variables RUMBO_URL, RUMBO_CLIENT_ID y RUMBO_CLIENT_SECRET
// del .env y `go test ./adaptadores/rumbo/ -run TestContrato -v`. El comando para PowerShell está en docs/TESTS.md.
//
// Sin esas variables se saltean: el secreto nunca va al repositorio.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"transferencias/puertos"
)

// Rumbo está publicado en un plan gratis que se duerme: el primer pedido puede tardar hasta un minuto.
const esperaParaDespertar = 90 * time.Second

var (
	despertarRumbo sync.Once
	rumboDespierto error
)

// clienteReal arma el Cliente contra Rumbo con las credenciales de las variables de entorno.
func clienteReal(t *testing.T) *Cliente {
	t.Helper()
	url, id, secreto := os.Getenv("RUMBO_URL"), os.Getenv("RUMBO_CLIENT_ID"), os.Getenv("RUMBO_CLIENT_SECRET")
	if url == "" || id == "" || secreto == "" {
		t.Skip("sin RUMBO_URL, RUMBO_CLIENT_ID y RUMBO_CLIENT_SECRET: el test de contrato necesita el Rumbo real")
	}
	c := &Cliente{BaseURL: url, ClientID: id, ClientSecret: secreto,
		HTTP: &http.Client{Timeout: esperaParaDespertar}, Registro: registroVacio{}}

	despertarRumbo.Do(func() {
		limite := time.Now().Add(esperaParaDespertar)
		for {
			_, _, rumboDespierto = c.obtenerToken(true)
			if rumboDespierto == nil || time.Now().After(limite) {
				return
			}
			time.Sleep(5 * time.Second)
		}
	})
	if rumboDespierto != nil {
		t.Fatalf("Rumbo no respondió en %v: %v", esperaParaDespertar, rumboDespierto)
	}
	return c
}

// consultar hace un GET a Rumbo con nuestro Cliente y devuelve el código y el cuerpo como JSON genérico, para
// revisar campo por campo lo que llegó y no solo lo que nuestras structs leen.
func consultar(t *testing.T, c *Cliente, ruta string) (int, map[string]any) {
	t.Helper()
	cuerpo, codigo, err := c.pedir(http.MethodGet, ruta, nil, "", false)
	if err != nil {
		t.Fatalf("GET %s falló: %v", ruta, err)
	}
	var datos map[string]any
	if err := json.Unmarshal(cuerpo, &datos); err != nil {
		t.Fatalf("GET %s respondió %d con un cuerpo que no es un objeto JSON: %s", ruta, codigo, cuerpo)
	}
	return codigo, datos
}

// Las revisiones devuelven la lista de problemas en lugar de fallar el test directamente. Así las mismas
// revisiones corren contra el Rumbo real (acá) y contra respuestas rotas a propósito
// (contrato_cambios_test.go), para demostrar que detectan un cambio incompatible.

// faltan devuelve un problema por cada campo que no está en el objeto.
func faltan(donde string, objeto map[string]any, campos ...string) []string {
	var problemas []string
	for _, campo := range campos {
		if _, ok := objeto[campo]; !ok {
			problemas = append(problemas, fmt.Sprintf("En %s falta el campo %q, que el contrato marca como obligatorio. Llegó: %v", donde, campo, objeto))
		}
	}
	return problemas
}

// noEsFechaHora devuelve un problema si el campo no es una fecha y hora RFC 3339, el formato que leemos con time.Time.
func noEsFechaHora(donde string, objeto map[string]any, campo string) []string {
	texto, ok := objeto[campo].(string)
	if _, err := time.Parse(time.RFC3339, texto); !ok || err != nil {
		return []string{fmt.Sprintf("En %s, %q tenía que ser una fecha y hora RFC 3339, pero llegó %v", donde, campo, objeto[campo])}
	}
	return nil
}

// revisarDisponibilidad revisa que la disponibilidad traiga fecha y franjas, y cada franja inicio, fin y disponible.
func revisarDisponibilidad(datos map[string]any) []string {
	problemas := faltan("la disponibilidad", datos, "fecha", "franjas")
	franjas, ok := datos["franjas"].([]any)
	if !ok {
		return append(problemas, fmt.Sprintf("franjas tenía que ser una lista, pero llegó %v", datos["franjas"]))
	}
	for i, valor := range franjas {
		donde := fmt.Sprintf("la franja %d", i+1)
		franja, ok := valor.(map[string]any)
		if !ok {
			problemas = append(problemas, fmt.Sprintf("%s tenía que ser un objeto, pero llegó %v", donde, valor))
			continue
		}
		problemas = append(problemas, faltan(donde, franja, "inicio", "fin", "disponible", "traslados_disponibles", "kg_disponibles")...)
		problemas = append(problemas, noEsFechaHora(donde, franja, "inicio")...)
		problemas = append(problemas, noEsFechaHora(donde, franja, "fin")...)
		if _, ok := franja["disponible"].(bool); !ok {
			problemas = append(problemas, fmt.Sprintf("En %s, disponible tenía que ser true o false, pero llegó %v", donde, franja["disponible"]))
		}
	}
	return problemas
}

// estadosDeRumbo son los estados de un traslado que están en el contrato y sabemos traducir.
var estadosDeRumbo = []string{"PENDIENTE", "PROGRAMADO", "ASIGNADO", "EN_CURSO", "COMPLETADO", "CANCELADO", "NO_REALIZADO", "INTERRUMPIDO"}

// revisarListaDeTraslados revisa que la lista traiga resultados y total, y cada traslado los campos
// obligatorios y un estado que sabemos traducir.
func revisarListaDeTraslados(datos map[string]any) []string {
	problemas := faltan("la lista de traslados", datos, "resultados", "total")
	if _, ok := datos["total"].(float64); !ok {
		problemas = append(problemas, fmt.Sprintf("total tenía que ser un número, pero llegó %v", datos["total"]))
	}
	resultados, ok := datos["resultados"].([]any)
	if !ok {
		return append(problemas, fmt.Sprintf("resultados tenía que ser una lista, pero llegó %v", datos["resultados"]))
	}
	for _, valor := range resultados {
		traslado, ok := valor.(map[string]any)
		if !ok {
			problemas = append(problemas, fmt.Sprintf("un traslado tenía que ser un objeto, pero llegó %v", valor))
			continue
		}
		donde := "el traslado " + toString(traslado["id"])
		problemas = append(problemas, faltan(donde, traslado, "id", "estado", "cosa", "origen", "destino", "franja", "creado_en", "actualizado_en")...)
		problemas = append(problemas, noEsFechaHora(donde, traslado, "actualizado_en")...)
		if franja, ok := traslado["franja"].(map[string]any); ok {
			problemas = append(problemas, noEsFechaHora(donde+" (franja)", franja, "inicio")...)
			problemas = append(problemas, noEsFechaHora(donde+" (franja)", franja, "fin")...)
		}
		if estado := toString(traslado["estado"]); !slices.Contains(estadosDeRumbo, estado) {
			problemas = append(problemas, fmt.Sprintf("En %s llegó el estado %q, que no está en el contrato ni sabemos traducir", donde, estado))
		}
	}
	return problemas
}

// reportar marca el test como fallido con cada problema encontrado.
func reportar(t *testing.T, problemas []string) {
	t.Helper()
	for _, problema := range problemas {
		t.Error(problema)
	}
}

// El token trae access_token y expira_en_segundos, y con él Rumbo acepta los pedidos.
func TestContrato_Token(t *testing.T) {
	c := clienteReal(t)

	token, _, err := c.obtenerToken(true)
	if err != nil || token == "" {
		t.Fatalf("Se esperaba un token, pero se obtuvo %q y el error %v", token, err)
	}
	if time.Until(c.tokenVence) <= time.Minute {
		t.Errorf("Se esperaba un expira_en_segundos de más de un minuto, pero el token vence en %v", time.Until(c.tokenVence))
	}
}

// Con credenciales incorrectas Rumbo responde 401 NO_AUTENTICADO, y nuestro Cliente no se queda con un token.
func TestContrato_CredencialesIncorrectas(t *testing.T) {
	real := clienteReal(t)
	c := &Cliente{BaseURL: real.BaseURL, ClientID: real.ClientID, ClientSecret: "no-es-el-secreto",
		HTTP: real.HTTP, Registro: registroVacio{}}

	_, reintentable, err := c.obtenerToken(true)
	if err == nil {
		t.Fatal("Se esperaba un error con un secreto incorrecto, pero Rumbo dio un token")
	}
	if reintentable {
		t.Errorf("Un 401 es un error del pedido y no se tiene que reintentar, pero quedó como reintentable: %v", err)
	}
}

// La disponibilidad de mañana trae fecha y franjas, y cada franja inicio, fin y disponible.
func TestContrato_Disponibilidad(t *testing.T) {
	c := clienteReal(t)
	manana := time.Now().In(argentina).AddDate(0, 0, 1)

	codigo, datos := consultar(t, c, "/disponibilidad?fecha="+manana.Format("2006-01-02"))
	if codigo != http.StatusOK {
		t.Fatalf("Se esperaba 200 para la disponibilidad de mañana, pero Rumbo respondió %d: %v", codigo, datos)
	}
	reportar(t, revisarDisponibilidad(datos))

	// Y nuestro adaptador la lee sin error.
	if _, err := c.Franjas(manana); err != nil {
		t.Errorf("El adaptador no pudo leer la disponibilidad: %v", err)
	}
}

// La lista de traslados trae resultados y total. Cada traslado trae los campos obligatorios y un estado que
// sabemos traducir: si Rumbo agrega un estado nuevo, este test lo avisa.
func TestContrato_ListaDeTraslados(t *testing.T) {
	c := clienteReal(t)

	codigo, datos := consultar(t, c, "/traslados?pagina=1&tamanio=100")
	if codigo != http.StatusOK {
		t.Fatalf("Se esperaba 200 para la lista de traslados, pero Rumbo respondió %d: %v", codigo, datos)
	}
	if resultados, _ := datos["resultados"].([]any); len(resultados) == 0 {
		t.Log("Todavía no tenemos traslados en Rumbo: solo se revisó la forma de la lista.")
	}
	reportar(t, revisarListaDeTraslados(datos))

	// Y nuestro adaptador lee todas las páginas sin error.
	if _, _, err := c.Cambios(time.Time{}); err != nil {
		t.Errorf("El adaptador no pudo leer la lista de traslados: %v", err)
	}
}

// Un traslado que no existe responde 404 NO_ENCONTRADA, y nuestro adaptador lo toma como error del pedido.
func TestContrato_TrasladoQueNoExiste(t *testing.T) {
	c := clienteReal(t)

	codigo, datos := consultar(t, c, "/traslados/no-existe-test-de-contrato")
	if codigo != http.StatusNotFound {
		t.Fatalf("Se esperaba 404 para un traslado que no existe, pero Rumbo respondió %d: %v", codigo, datos)
	}
	if datos["codigo"] != "NO_ENCONTRADA" {
		t.Errorf("Se esperaba el código NO_ENCONTRADA, pero llegó %v", datos["codigo"])
	}
	cuerpo, _ := json.Marshal(datos)
	if err := leerProblema(cuerpo, codigo); !errors.Is(err, puertos.ErrRechazoDelPedido) {
		t.Errorf("Se esperaba que el adaptador lo tome como ErrRechazoDelPedido, pero se obtuvo %v", err)
	}
}

func toString(valor any) string {
	texto, _ := valor.(string)
	return texto
}
