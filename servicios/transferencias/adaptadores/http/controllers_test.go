package http

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"transferencias/aplicacion"
	"transferencias/dominio"
	"transferencias/puertos"
)

// Versiones falsas de los puertos, para probar el adaptador HTTP con los casos de uso reales.

// repoMemoria guarda copias, como MongoDB: lo que se cambia después de guardar no cambia lo guardado.
type repoMemoria struct {
	mu             sync.Mutex
	transferencias map[string]dominio.Transferencia
}

func (r *repoMemoria) Guardar(t *dominio.Transferencia) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.transferencias[t.ID] = *t
	return nil
}

func (r *repoMemoria) Obtener(id string) (*dominio.Transferencia, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	t, existe := r.transferencias[id]
	if !existe {
		return nil, puertos.ErrNoExiste
	}
	return &t, nil
}

func (r *repoMemoria) Listar(filtro puertos.Filtro) ([]*dominio.Transferencia, int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	lista := []*dominio.Transferencia{}
	for _, t := range r.transferencias {
		lista = append(lista, &t)
	}
	return lista, int64(len(lista)), nil
}

func (r *repoMemoria) PendientesDeEnvio() ([]*dominio.Transferencia, error) { return nil, nil }
func (r *repoMemoria) UltimaConsulta() (time.Time, error)                   { return time.Time{}, nil }
func (r *repoMemoria) GuardarUltimaConsulta(time.Time) error                { return nil }

// inventarioFalso tiene 10 disponibles del producto 1 en el origen. El producto 99 no existe.
type inventarioFalso struct{}

func (inventarioFalso) NombreProducto(productoID uint, trackID string) (string, error) {
	if productoID == 99 {
		return "", puertos.ErrNoExiste
	}
	return "Harina 000", nil
}

func (inventarioFalso) Reservar(t *dominio.Transferencia, trackID string) error {
	if t.Cantidad > 10 {
		return puertos.ErrSinStock
	}
	return nil
}

func (inventarioFalso) Liberar(transferenciaID, trackID string) error { return nil }

// sucursalesFalsas tiene las sucursales 1 a 3. Con caida, Sucursales no responde.
type sucursalesFalsas struct{ caida bool }

func (s sucursalesFalsas) Obtener(sucursalID uint, trackID string) (dominio.Ubicacion, error) {
	if s.caida {
		return dominio.Ubicacion{}, puertos.ErrNoDisponible
	}
	if sucursalID > 3 {
		return dominio.Ubicacion{}, puertos.ErrNoExiste
	}
	return dominio.Ubicacion{Nombre: fmt.Sprintf("Sucursal %d", sucursalID)}, nil
}

type eventosFalsos struct{}

func (eventosFalsos) Publicar(puertos.Evento) error { return nil }

type registroFalso struct{}

func (registroFalso) Escribir(trackID, nivel, mensaje string) {}

// nuevoRouter arma las rutas de Transferencias con el Servicio real y los puertos falsos.
func nuevoRouter(sucursales sucursalesFalsas) *gin.Engine {
	ids := 0
	var mu sync.Mutex
	servicio := &aplicacion.Servicio{
		Repo: &repoMemoria{transferencias: map[string]dominio.Transferencia{}}, Inventario: inventarioFalso{},
		Sucursales: sucursales, Eventos: eventosFalsos{}, Registro: registroFalso{},
		Ahora: time.Now,
		NuevoID: func() string {
			mu.Lock()
			defer mu.Unlock()
			ids++
			return fmt.Sprintf("id-%d", ids)
		},
	}
	controllers := Controllers{Servicio: servicio, Registro: registroFalso{}}

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.POST("/api/transfers", controllers.Crear)
	router.GET("/api/transfers", controllers.Listar)
	router.GET("/api/transfers/:transferId", controllers.Obtener)
	router.POST("/api/transfers/:transferId/cancel", controllers.Cancelar)
	return router
}

// Los headers que agrega el gateway con los datos del token.
var (
	vendedorDe1 = []string{"X-User-ID", "3", "X-User-Role", "VENDEDOR", "X-User-Branch", "1"}
	vendedorDe3 = []string{"X-User-ID", "4", "X-User-Role", "VENDEDOR", "X-User-Branch", "3"}
)

func enviar(router *gin.Engine, metodo, ruta, cuerpo string, headers ...string) *httptest.ResponseRecorder {
	pedido := httptest.NewRequest(metodo, ruta, strings.NewReader(cuerpo))
	pedido.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(headers); i += 2 {
		pedido.Header.Set(headers[i], headers[i+1])
	}
	respuesta := httptest.NewRecorder()
	router.ServeHTTP(respuesta, pedido)
	return respuesta
}

type respuestaJSON struct {
	ID         string         `json:"id"`
	Status     dominio.Estado `json:"status"`
	OriginName string         `json:"originBranchName"`
	Product    string         `json:"productName"`
	Code       string         `json:"code"`
	Message    string         `json:"message"`
}

func leer(t *testing.T, respuesta *httptest.ResponseRecorder) respuestaJSON {
	t.Helper()
	var cuerpo respuestaJSON
	if err := json.Unmarshal(respuesta.Body.Bytes(), &cuerpo); err != nil {
		t.Fatalf("La respuesta no es JSON: %q", respuesta.Body.String())
	}
	return cuerpo
}

const pedidoDe1a2 = `{"productId":1,"quantity":4,"originBranchId":1,"destinationBranchId":2}`

func TestCrear_Responde201Reservada(t *testing.T) {
	router := nuevoRouter(sucursalesFalsas{})

	respuesta := enviar(router, http.MethodPost, "/api/transfers", pedidoDe1a2, vendedorDe1...)

	cuerpo := leer(t, respuesta)
	if respuesta.Code != http.StatusCreated || cuerpo.Status != dominio.Reservada || cuerpo.OriginName != "Sucursal 1" || cuerpo.Product != "Harina 000" {
		t.Errorf("Se esperaba 201 RESERVADA con los nombres, pero se obtuvo %d %s", respuesta.Code, respuesta.Body.String())
	}
}

// Sin stock la transferencia se crea igual (201) y el estado dice qué pasó.
func TestCrear_SinStock_Responde201(t *testing.T) {
	router := nuevoRouter(sucursalesFalsas{})

	respuesta := enviar(router, http.MethodPost, "/api/transfers", `{"productId":1,"quantity":50,"originBranchId":1,"destinationBranchId":2}`, vendedorDe1...)

	if cuerpo := leer(t, respuesta); respuesta.Code != http.StatusCreated || cuerpo.Status != dominio.SinStock {
		t.Errorf("Se esperaba 201 SIN_STOCK, pero se obtuvo %d %s", respuesta.Code, respuesta.Body.String())
	}
}

func TestCrear_Errores(t *testing.T) {
	router := nuevoRouter(sucursalesFalsas{})
	ayer := time.Now().Add(-24 * time.Hour).UTC().Format(time.RFC3339)
	casos := []struct {
		nombre, cuerpo string
		headers        []string
		status         int
		code           string
	}{
		{"cuerpo que no es JSON", `no es JSON`, vendedorDe1, http.StatusBadRequest, "INVALID_REQUEST"},
		{"sin cantidad", `{"productId":1,"originBranchId":1,"destinationBranchId":2}`, vendedorDe1, http.StatusBadRequest, "INVALID_REQUEST"},
		{"cantidad negativa", `{"productId":1,"quantity":-4,"originBranchId":1,"destinationBranchId":2}`, vendedorDe1, http.StatusBadRequest, "INVALID_REQUEST"},
		{"misma sucursal", `{"productId":1,"quantity":4,"originBranchId":1,"destinationBranchId":1}`, vendedorDe1, http.StatusBadRequest, "INVALID_REQUEST"},
		{"hora de llegada sin formato ISO", `{"productId":1,"quantity":4,"originBranchId":1,"destinationBranchId":2,"desiredArrival":"mañana"}`, vendedorDe1, http.StatusBadRequest, "INVALID_REQUEST"},
		{"hora de llegada pasada", `{"productId":1,"quantity":4,"originBranchId":1,"destinationBranchId":2,"desiredArrival":"` + ayer + `"}`, vendedorDe1, http.StatusBadRequest, "INVALID_REQUEST"},
		{"vendedor de otra sucursal", pedidoDe1a2, vendedorDe3, http.StatusForbidden, "FORBIDDEN"},
		{"destino que no existe", `{"productId":1,"quantity":4,"originBranchId":1,"destinationBranchId":9}`, vendedorDe1, http.StatusNotFound, "BRANCH_NOT_FOUND"},
		{"producto que no existe", `{"productId":99,"quantity":4,"originBranchId":1,"destinationBranchId":2}`, vendedorDe1, http.StatusNotFound, "PRODUCT_NOT_FOUND"},
	}
	for _, caso := range casos {
		t.Run(caso.nombre, func(t *testing.T) {
			respuesta := enviar(router, http.MethodPost, "/api/transfers", caso.cuerpo, caso.headers...)

			if cuerpo := leer(t, respuesta); respuesta.Code != caso.status || cuerpo.Code != caso.code {
				t.Errorf("Se esperaba %d %s, pero se obtuvo %d %s", caso.status, caso.code, respuesta.Code, respuesta.Body.String())
			}
		})
	}
}

// Los errores del dominio llegan al usuario como una oración: empiezan con mayúscula y terminan en punto.
func TestCrear_MensajeDelDominio(t *testing.T) {
	router := nuevoRouter(sucursalesFalsas{})

	respuesta := enviar(router, http.MethodPost, "/api/transfers", `{"productId":1,"quantity":4,"originBranchId":1,"destinationBranchId":1}`, vendedorDe1...)

	mensaje := leer(t, respuesta).Message
	if mensaje == "" || strings.ToUpper(mensaje[:1]) != mensaje[:1] || !strings.HasSuffix(mensaje, ".") {
		t.Errorf("Se esperaba un mensaje con mayúscula y punto, pero se obtuvo %q", mensaje)
	}
}

// Si Sucursales no responde no se crea nada y el usuario recibe 503 para reintentar.
func TestCrear_SucursalesCaida_Responde503(t *testing.T) {
	router := nuevoRouter(sucursalesFalsas{caida: true})

	respuesta := enviar(router, http.MethodPost, "/api/transfers", pedidoDe1a2, vendedorDe1...)
	lista := enviar(router, http.MethodGet, "/api/transfers", "")

	if cuerpo := leer(t, respuesta); respuesta.Code != http.StatusServiceUnavailable || cuerpo.Code != "SERVICE_UNAVAILABLE" {
		t.Errorf("Se esperaba 503 SERVICE_UNAVAILABLE, pero se obtuvo %d %s", respuesta.Code, respuesta.Body.String())
	}
	if !strings.Contains(lista.Body.String(), `"total":0`) {
		t.Errorf("No se tenía que crear ninguna transferencia, pero la lista es %s", lista.Body.String())
	}
}

func TestObtener_NoExiste_Responde404(t *testing.T) {
	router := nuevoRouter(sucursalesFalsas{})

	respuesta := enviar(router, http.MethodGet, "/api/transfers/no-existe", "")

	if cuerpo := leer(t, respuesta); respuesta.Code != http.StatusNotFound || cuerpo.Code != "TRANSFER_NOT_FOUND" {
		t.Errorf("Se esperaba 404 TRANSFER_NOT_FOUND, pero se obtuvo %d %s", respuesta.Code, respuesta.Body.String())
	}
}

// Una transferencia que todavía no salió a Rumbo se cancela en el momento; la segunda vez ya no se puede (409).
func TestCancelar_Responde200YDespues409(t *testing.T) {
	router := nuevoRouter(sucursalesFalsas{})
	creada := leer(t, enviar(router, http.MethodPost, "/api/transfers", pedidoDe1a2, vendedorDe1...))
	ruta := "/api/transfers/" + creada.ID + "/cancel"

	primera := enviar(router, http.MethodPost, ruta, `{"reason":"Se cargó mal"}`, vendedorDe1...)
	segunda := enviar(router, http.MethodPost, ruta, `{"reason":"Otra vez"}`, vendedorDe1...)

	if cuerpo := leer(t, primera); primera.Code != http.StatusOK || cuerpo.Status != dominio.Cancelada {
		t.Errorf("Se esperaba 200 CANCELADA, pero se obtuvo %d %s", primera.Code, primera.Body.String())
	}
	if cuerpo := leer(t, segunda); segunda.Code != http.StatusConflict || cuerpo.Code != "NOT_CANCELLABLE" {
		t.Errorf("Se esperaba 409 NOT_CANCELLABLE, pero se obtuvo %d %s", segunda.Code, segunda.Body.String())
	}
}

func TestCancelar_Errores(t *testing.T) {
	router := nuevoRouter(sucursalesFalsas{})
	creada := leer(t, enviar(router, http.MethodPost, "/api/transfers", pedidoDe1a2, vendedorDe1...))
	ruta := "/api/transfers/" + creada.ID + "/cancel"

	sinMotivo := enviar(router, http.MethodPost, ruta, `{}`, vendedorDe1...)
	otraSucursal := enviar(router, http.MethodPost, ruta, `{"reason":"No es mía"}`, vendedorDe3...)
	noExiste := enviar(router, http.MethodPost, "/api/transfers/no-existe/cancel", `{"reason":"x"}`, vendedorDe1...)
	sigue := leer(t, enviar(router, http.MethodGet, "/api/transfers/"+creada.ID, ""))

	if sinMotivo.Code != http.StatusBadRequest {
		t.Errorf("Sin motivo se esperaba 400, pero se obtuvo %d", sinMotivo.Code)
	}
	if cuerpo := leer(t, otraSucursal); otraSucursal.Code != http.StatusForbidden || cuerpo.Code != "FORBIDDEN" {
		t.Errorf("El vendedor de otra sucursal tenía que recibir 403, pero se obtuvo %d %s", otraSucursal.Code, otraSucursal.Body.String())
	}
	if noExiste.Code != http.StatusNotFound {
		t.Errorf("Con una transferencia que no existe se esperaba 404, pero se obtuvo %d", noExiste.Code)
	}
	if sigue.Status != dominio.Reservada {
		t.Errorf("La transferencia tenía que seguir RESERVADA, pero está %s", sigue.Status)
	}
}

func TestListar_ParametrosInvalidos_Responde400(t *testing.T) {
	router := nuevoRouter(sucursalesFalsas{})

	for _, query := range []string{"branchId=abc", "branchId=0", "page=0", "size=101", "size=x"} {
		respuesta := enviar(router, http.MethodGet, "/api/transfers?"+query, "")

		if cuerpo := leer(t, respuesta); respuesta.Code != http.StatusBadRequest || cuerpo.Code != "INVALID_REQUEST" {
			t.Errorf("Con %s se esperaba 400 INVALID_REQUEST, pero se obtuvo %d", query, respuesta.Code)
		}
	}
}
