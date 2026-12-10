package aplicacion

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"transferencias/adaptadores/rumbo"
	"transferencias/dominio"
	"transferencias/puertos"
)

// El adaptador real procesa una respuesta 201 PENDIENTE de Rumbo 5.0.0 y el caso de uso conserva la reserva.
func TestRumbo5_PendienteNoDuplicaLaReservaYPermiteCancelar(t *testing.T) {
	e := nuevoEscenario()
	e.ahora = time.Date(2026, 11, 20, 11, 0, 0, 0, time.UTC)
	t.Cleanup(e.servicio.publicando.Wait)
	transferencia, err := e.servicio.Crear(pedido(4), vendedor1, "track-pendiente")
	if err != nil {
		t.Fatal(err)
	}
	e.servicio.publicando.Wait()

	const idRumbo = "sol-7f3a9c"
	const desde = "2026-11-20T10:00:00-03:00"
	const hasta = "2026-11-20T12:00:00-03:00"
	const franjaReservada = `{"inicio":"` + desde + `","fin":"` + hasta + `"}`
	pendiente := fmt.Sprintf(`{"id":%q,"referencia_externa":%q,"estado":"PENDIENTE",
		"cosa":{"descripcion":"Harina 000","cantidad":4},
		"origen":{"nombre":"Sucursal 1","direccion":"Origen"},
		"destino":{"nombre":"Sucursal 2","direccion":"Destino"},
		"franja":%s,"creado_en":"2026-11-20T08:00:00-03:00","actualizado_en":"2026-11-20T08:00:00-03:00"}`,
		idRumbo, transferencia.ID, franjaReservada)
	var reservas, cancelaciones atomic.Int32
	servidor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "POST /auth/token":
			fmt.Fprint(w, `{"access_token":"token-de-prueba","token_type":"Bearer","expira_en_segundos":3600}`)
		case "GET /disponibilidad":
			fmt.Fprintf(w, `{"fecha":"2026-11-20","franjas":[{"inicio":%q,"fin":%q,"disponible":true}]}`, desde, hasta)
		case "POST /traslados":
			reservas.Add(1)
			if r.Header.Get("Idempotency-Key") == "" {
				t.Error("se envió la reserva sin clave de idempotencia")
			}
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, pendiente)
		case "GET /traslados":
			fmt.Fprintf(w, `{"resultados":[%s],"pagina":1,"tamanio":100,"total":1}`, pendiente)
		case "POST /traslados/" + idRumbo + "/cancelacion":
			cancelaciones.Add(1)
			fmt.Fprintf(w, `{"id":%q,"referencia_externa":%q,"estado":"CANCELADO",
				"cancelacion":{"motivo":"Fin del ensayo"},"actualizado_en":"2026-11-20T08:00:01-03:00"}`,
				idRumbo, transferencia.ID)
		default:
			t.Errorf("pedido inesperado a Rumbo: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(servidor.Close)
	e.servicio.Transporte = &rumbo.Cliente{
		BaseURL: servidor.URL, ClientID: "id-de-prueba", ClientSecret: "secreto-de-prueba",
		HTTP: servidor.Client(), Registro: registroFalso{},
	}

	e.servicio.EnviarPendientes()
	e.servicio.publicando.Wait()
	guardada, err := e.repo.Obtener(transferencia.ID)
	if err != nil || guardada.Estado != dominio.Programada || guardada.IDRumbo != idRumbo || guardada.Franja == nil {
		t.Fatalf("se esperaba conservar la reserva y el ID de Rumbo: %+v (%v)", guardada, err)
	}
	if disponible := e.inventario.disponible["1-1"]; disponible != 6 {
		t.Fatalf("se esperaban 6 unidades disponibles en el origen, hay %d", disponible)
	}

	e.servicio.ConsultarCambios()
	e.servicio.publicando.Wait()
	e.servicio.EnviarPendientes()
	e.servicio.EnviarPendientes()
	if total := reservas.Load(); total != 1 {
		t.Fatalf("se esperaba un solo POST de reserva, hubo %d", total)
	}

	if _, err := e.servicio.Cancelar(transferencia.ID, vendedor1, "Fin del ensayo"); err != nil {
		t.Fatal(err)
	}
	e.servicio.EnviarPendientes()
	e.servicio.publicando.Wait()
	if guardada.Estado != dominio.Cancelada || cancelaciones.Load() != 1 || reservas.Load() != 1 {
		t.Fatalf("estado %s, %d reservas y %d cancelaciones", guardada.Estado, reservas.Load(), cancelaciones.Load())
	}
	if !slices.Contains(e.eventos.tipos(transferencia.ID), puertos.TrasladoCancelado) {
		t.Fatal("faltó el evento para que Inventario libere la reserva")
	}
}
