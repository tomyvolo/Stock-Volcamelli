package rumbo

// Estos tests demuestran que el test de contrato detecta un cambio incompatible de Rumbo. Corren las mismas
// revisiones de contrato_test.go contra un Rumbo falso que primero responde como dice el contrato y después
// con un cambio por vez: un campo que falta, un tipo distinto, una fecha en otro formato o un estado nuevo.
// No necesitan internet ni las credenciales, así que corren con los unitarios.

import (
	"net/http"
	"strings"
	"testing"
)

const disponibilidadCorrecta = `{"fecha":"2026-12-05","franjas":[
	{"inicio":"2026-12-05T10:00:00-03:00","fin":"2026-12-05T12:00:00-03:00","disponible":true,"traslados_disponibles":3,"kg_disponibles":500}]}`

const trasladosCorrectos = `{"total":1,"resultados":[{"id":"sol-7f3a9c","estado":"PROGRAMADO",
	"cosa":{"descripcion":"Harina 000","cantidad":4},
	"origen":{"nombre":"Sucursal Centro","direccion":"Av. Colón 1234"},
	"destino":{"nombre":"Sucursal Cerro","direccion":"Av. Rafael Núñez 4500"},
	"franja":{"inicio":"2026-12-05T10:00:00-03:00","fin":"2026-12-05T12:00:00-03:00"},
	"creado_en":"2026-12-04T08:30:00-03:00","actualizado_en":"2026-12-04T08:30:00-03:00"}]}`

// respuestaDeRumbo pide la ruta a un Rumbo falso que responde cuerpo, con nuestro Cliente y el mismo
// consultar que usan los tests de contrato.
func respuestaDeRumbo(t *testing.T, ruta, cuerpo string) map[string]any {
	t.Helper()
	c, _ := nuevoCliente(t, func(w http.ResponseWriter, r *http.Request) {
		responderJSON(w, http.StatusOK, cuerpo)
	})
	_, datos := consultar(t, c, ruta)
	return datos
}

// Con las respuestas del contrato, las revisiones no encuentran nada: lo que detectan después es el cambio.
func TestRevision_RespuestaCorrecta(t *testing.T) {
	if problemas := revisarDisponibilidad(respuestaDeRumbo(t, "/disponibilidad", disponibilidadCorrecta)); len(problemas) > 0 {
		t.Errorf("La disponibilidad del contrato no tendría que tener problemas, pero se encontraron: %v", problemas)
	}
	if problemas := revisarListaDeTraslados(respuestaDeRumbo(t, "/traslados", trasladosCorrectos)); len(problemas) > 0 {
		t.Errorf("La lista del contrato no tendría que tener problemas, pero se encontraron: %v", problemas)
	}
}

// Cada cambio incompatible hace fallar la revisión, con un mensaje que dice qué cambió.
func TestRevision_DetectaCambiosIncompatibles(t *testing.T) {
	casos := []struct {
		nombre  string
		ruta    string
		cuerpo  string
		revisar func(map[string]any) []string
		avisa   string
	}{
		{"la franja ya no trae disponible", "/disponibilidad",
			strings.Replace(disponibilidadCorrecta, `"disponible":true,`, "", 1),
			revisarDisponibilidad, `falta el campo "disponible"`},
		{"disponible pasa a ser texto", "/disponibilidad",
			strings.Replace(disponibilidadCorrecta, `"disponible":true`, `"disponible":"si"`, 1),
			revisarDisponibilidad, "disponible tenía que ser true o false"},
		{"el inicio llega sin zona horaria", "/disponibilidad",
			strings.Replace(disponibilidadCorrecta, `"2026-12-05T10:00:00-03:00"`, `"2026-12-05 10:00"`, 1),
			revisarDisponibilidad, "RFC 3339"},
		{"franjas cambia de nombre", "/disponibilidad",
			strings.Replace(disponibilidadCorrecta, `"franjas"`, `"turnos"`, 1),
			revisarDisponibilidad, `falta el campo "franjas"`},
		{"aparece un estado nuevo", "/traslados",
			strings.Replace(trasladosCorrectos, `"PROGRAMADO"`, `"EN_ESPERA"`, 1),
			revisarListaDeTraslados, `el estado "EN_ESPERA"`},
		{"el traslado ya no trae actualizado_en", "/traslados",
			strings.Replace(trasladosCorrectos, `,"actualizado_en":"2026-12-04T08:30:00-03:00"`, "", 1),
			revisarListaDeTraslados, `falta el campo "actualizado_en"`},
		{"total pasa a ser texto", "/traslados",
			strings.Replace(trasladosCorrectos, `"total":1`, `"total":"1"`, 1),
			revisarListaDeTraslados, "total tenía que ser un número"},
	}
	for _, caso := range casos {
		t.Run(caso.nombre, func(t *testing.T) {
			problemas := caso.revisar(respuestaDeRumbo(t, caso.ruta, caso.cuerpo))
			if len(problemas) == 0 {
				t.Fatal("Se esperaba que la revisión detectara el cambio, pero no encontró ningún problema")
			}
			if !strings.Contains(strings.Join(problemas, "\n"), caso.avisa) {
				t.Errorf("Se esperaba un problema que dijera %q, pero se encontraron: %v", caso.avisa, problemas)
			}
		})
	}
}
