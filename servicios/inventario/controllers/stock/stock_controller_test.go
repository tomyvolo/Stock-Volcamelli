package stock

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"inventario/logs"
	"inventario/models/movements"
	"inventario/models/products"
	"inventario/models/reservations"
	"inventario/models/stock"
	branchesRepo "inventario/repositories/branches"
	productsRepo "inventario/repositories/products"
	repo "inventario/repositories/stock"
	services "inventario/services/stock"
	"inventario/utils"
)

// newRouter arma las rutas de stock con el service real y los Mocks. Existen las sucursales 1, 2 y 3.
// El producto 1 (Harina 000) tiene en la sucursal 3 un total de 10 con 4 reservadas, así que las consultas
// muestran 6 disponibles.
func newRouter(t *testing.T, branches branchesRepo.BranchesMock) (*gin.Engine, repo.StockChangesMock) {
	available := repo.StockMock{MockDB: []stock.StockModel{{BranchID: 3, ProductID: 1, ProductName: "Harina 000", Quantity: 6}}}
	return newRouterWith(t, available, branches)
}

// newRouterWith es newRouter con el repositorio de las consultas que pida el test.
func newRouterWith(t *testing.T, queries repo.StockRepo, branches branchesRepo.BranchesMock) (*gin.Engine, repo.StockChangesMock) {
	log.SetOutput(io.Discard) // el Store sin base escribe los logs en la consola
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	changes := repo.StockChangesMock{
		Stock:        map[string]stock.StockRow{repo.StockKey(1, 3): {ProductID: 1, BranchID: 3, Total: 10, Reserved: 4}},
		Reservations: map[string]reservations.ReservationModel{},
		Movements:    &[]movements.MovementModel{},
	}
	service := services.StockService{
		Repo:         queries,
		ProductsRepo: productsRepo.ProductsMock{MockDB: []products.ProductModel{{ID: 1, Name: "Harina 000"}}},
		Changes:      changes,
		Branches:     branches,
	}
	controller := StockController{Service: service, Logs: &logs.Store{}}

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.GET("/api/branches/:branchId/stock", controller.GetByBranch)
	router.GET("/api/branches/:branchId/products/:productId/stock", controller.GetByProduct)
	router.POST("/api/branches/:branchId/products/:productId/adjustments", controller.Adjust)
	router.POST("/api/branches/:branchId/products/:productId/stock/increase", controller.Increase)
	router.POST("/api/branches/:branchId/products/:productId/stock/decrease", controller.Decrease)
	router.GET("/api/branches/:branchId/products/:productId/movements", controller.Movements)
	return router, changes
}

// failingStock simula que el MySQL de Inventario no responde en las consultas de stock.
type failingStock struct{}

var errDB = errors.New("dial tcp 10.0.0.5:3306: connection refused")

func (failingStock) GetStockByBranch(branchID uint, lowStock bool) ([]stock.StockModel, error) {
	return nil, errDB
}

func (failingStock) GetStockByProduct(branchID, productID uint) (stock.StockModel, error) {
	return stock.StockModel{}, errDB
}

func threeBranches() branchesRepo.BranchesMock {
	return branchesRepo.BranchesMock{Existing: map[uint]bool{1: true, 2: true, 3: true}}
}

// send hace el pedido con los headers que agrega el gateway (de a pares: nombre, valor).
func send(router *gin.Engine, method, path, body string, headers ...string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(headers); i += 2 {
		request.Header.Set(headers[i], headers[i+1])
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	return response
}

func errorCode(t *testing.T, response *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("La respuesta no es JSON: %q", response.Body.String())
	}
	return body.Code
}

const adjustPath = "/api/branches/3/products/1/adjustments"

// El ajuste responde el total, lo reservado y el disponible que quedan.
func TestAdjust_Returns200WithAvailable(t *testing.T) {
	router, changes := newRouter(t, threeBranches())

	response := send(router, http.MethodPost, adjustPath, `{"type":"ENTRADA","quantity":5,"reason":"Llegó mercadería"}`,
		"X-User-Role", "ADMIN_SUCURSAL", "X-User-Branch", "3")

	var body struct{ Total, Reserved, Available int }
	json.Unmarshal(response.Body.Bytes(), &body)
	if response.Code != http.StatusOK || body.Total != 15 || body.Reserved != 4 || body.Available != 11 {
		t.Errorf("Se esperaba 200 con total 15, reservado 4 y disponible 11, pero se obtuvo %d %s", response.Code, response.Body.String())
	}
	if len(*changes.Movements) != 1 {
		t.Errorf("Se esperaba un movimiento, pero hay %d", len(*changes.Movements))
	}
}

// El gateway deja pasar al admin de sucursal, pero que ajuste solo la suya lo controla el service con los
// headers del gateway (403). El vendedor y un pedido sin rol también se rechazan.
func TestAdjust_NotAllowed_Returns403(t *testing.T) {
	router, changes := newRouter(t, threeBranches())
	casos := map[string][]string{
		"vendedor":               {"X-User-Role", "VENDEDOR", "X-User-Branch", "3"},
		"admin de otra sucursal": {"X-User-Role", "ADMIN_SUCURSAL", "X-User-Branch", "1"},
		"sin rol":                {},
	}
	for nombre, headers := range casos {
		t.Run(nombre, func(t *testing.T) {
			response := send(router, http.MethodPost, adjustPath, `{"type":"ENTRADA","quantity":5,"reason":"Prueba"}`, headers...)

			if response.Code != http.StatusForbidden || errorCode(t, response) != utils.CodeForbidden {
				t.Errorf("Se esperaba 403 FORBIDDEN, pero se obtuvo %d %s", response.Code, response.Body.String())
			}
		})
	}
	if row := changes.Stock[repo.StockKey(1, 3)]; row.Total != 10 || len(*changes.Movements) != 0 {
		t.Errorf("El stock no tenía que cambiar, pero quedó %+v con %d movimientos", row, len(*changes.Movements))
	}
}

func TestAdjust_Errors(t *testing.T) {
	router, _ := newRouter(t, threeBranches())
	director := []string{"X-User-Role", "DIRECTOR"}
	casos := []struct {
		nombre, path, body string
		status             int
		code               string
	}{
		{"tipo que no existe", adjustPath, `{"type":"REGALO","quantity":5,"reason":"x"}`, http.StatusBadRequest, utils.CodeInvalidRequest},
		{"cantidad negativa", adjustPath, `{"type":"ENTRADA","quantity":-5,"reason":"x"}`, http.StatusBadRequest, utils.CodeInvalidRequest},
		{"sin motivo", adjustPath, `{"type":"ENTRADA","quantity":5}`, http.StatusBadRequest, utils.CodeInvalidRequest},
		{"id de sucursal que no es un número", "/api/branches/abc/products/1/adjustments", `{"type":"ENTRADA","quantity":5,"reason":"x"}`, http.StatusBadRequest, utils.CodeInvalidRequest},
		{"sucursal que no existe", "/api/branches/9/products/1/adjustments", `{"type":"ENTRADA","quantity":5,"reason":"x"}`, http.StatusNotFound, utils.CodeBranchNotFound},
		{"producto que no existe", "/api/branches/3/products/9/adjustments", `{"type":"ENTRADA","quantity":5,"reason":"x"}`, http.StatusNotFound, utils.CodeProductNotFound},
		{"salida que deja el total por debajo de lo reservado", adjustPath, `{"type":"SALIDA","quantity":7,"reason":"Rotura"}`, http.StatusConflict, utils.CodeInsufficientStock},
	}
	for _, caso := range casos {
		t.Run(caso.nombre, func(t *testing.T) {
			response := send(router, http.MethodPost, caso.path, caso.body, director...)

			if response.Code != caso.status || errorCode(t, response) != caso.code {
				t.Errorf("Se esperaba %d %s, pero se obtuvo %d %s", caso.status, caso.code, response.Code, response.Body.String())
			}
		})
	}
}

// Si Sucursales no responde, el ajuste no se hace y responde 503: no sabemos si la sucursal existe.
func TestAdjust_BranchesDown_Returns503(t *testing.T) {
	router, changes := newRouter(t, branchesRepo.BranchesMock{Err: errors.New("sucursales no responde")})

	response := send(router, http.MethodPost, adjustPath, `{"type":"ENTRADA","quantity":5,"reason":"x"}`, "X-User-Role", "DIRECTOR")

	if response.Code != http.StatusServiceUnavailable || errorCode(t, response) != utils.CodeServiceUnavailable {
		t.Errorf("Se esperaba 503 SERVICE_UNAVAILABLE, pero se obtuvo %d %s", response.Code, response.Body.String())
	}
	if changes.Stock[repo.StockKey(1, 3)].Total != 10 {
		t.Errorf("El stock no tenía que cambiar")
	}
}

// El grupo consumidor no puede restar más de lo disponible (10 - 4 reservadas = 6).
func TestDecrease_MoreThanAvailable_Returns409(t *testing.T) {
	router, _ := newRouter(t, threeBranches())

	response := send(router, http.MethodPost, "/api/branches/3/products/1/stock/decrease", `{"quantity":7,"reason":"Venta"}`)

	if response.Code != http.StatusConflict || errorCode(t, response) != utils.CodeInsufficientStock {
		t.Errorf("Se esperaba 409 INSUFFICIENT_STOCK, pero se obtuvo %d %s", response.Code, response.Body.String())
	}
}

// La consulta responde el disponible de cada producto, con lowStock=true solo los que tienen 5 o menos,
// y una sucursal sin productos responde la lista vacía ([]), no null.
func TestGetByBranch_Returns200(t *testing.T) {
	router, _ := newRouter(t, threeBranches())
	casos := []struct {
		path  string
		items int
	}{
		{"/api/branches/3/stock", 1},
		{"/api/branches/3/stock?lowStock=true", 0},
		{"/api/branches/2/stock", 0},
	}
	for _, caso := range casos {
		response := send(router, http.MethodGet, caso.path, "")

		var body struct {
			Items []stock.StockModel `json:"items"`
		}
		json.Unmarshal(response.Body.Bytes(), &body)
		if response.Code != http.StatusOK || body.Items == nil || len(body.Items) != caso.items {
			t.Errorf("En %s se esperaba 200 con %d productos, pero se obtuvo %d %s", caso.path, caso.items, response.Code, response.Body.String())
		}
	}
	response := send(router, http.MethodGet, "/api/branches/3/stock", "")
	if !strings.Contains(response.Body.String(), `"quantity":6`) {
		t.Errorf("Se esperaban 6 disponibles (10 - 4 reservadas), pero se obtuvo %s", response.Body.String())
	}
}

// Un producto sin stock cargado en la sucursal responde 0 disponibles; uno que no existe, 404.
func TestGetByProduct(t *testing.T) {
	router, _ := newRouter(t, threeBranches())
	casos := []struct {
		nombre, path string
		status       int
		code         string
		quantity     int
	}{
		{"con stock", "/api/branches/3/products/1/stock", http.StatusOK, "", 6},
		{"sin stock en la sucursal", "/api/branches/2/products/1/stock", http.StatusOK, "", 0},
		{"producto que no existe", "/api/branches/3/products/9/stock", http.StatusNotFound, utils.CodeProductNotFound, 0},
		{"id que no es un número", "/api/branches/3/products/abc/stock", http.StatusBadRequest, utils.CodeInvalidRequest, 0},
	}
	for _, caso := range casos {
		t.Run(caso.nombre, func(t *testing.T) {
			response := send(router, http.MethodGet, caso.path, "")

			if response.Code != caso.status {
				t.Fatalf("Se esperaba %d, pero se obtuvo %d %s", caso.status, response.Code, response.Body.String())
			}
			if caso.code != "" {
				if errorCode(t, response) != caso.code {
					t.Errorf("Se esperaba %s, pero se obtuvo %s", caso.code, response.Body.String())
				}
				return
			}
			var body stock.StockModel
			json.Unmarshal(response.Body.Bytes(), &body)
			if body.Quantity != caso.quantity || body.ProductName != "Harina 000" {
				t.Errorf("Se esperaban %d disponibles de Harina 000, pero se obtuvo %s", caso.quantity, response.Body.String())
			}
		})
	}
}

// Si MySQL no responde, las consultas responden 500 sin el detalle del error, que tiene datos internos.
func TestQueries_DBError_Returns500(t *testing.T) {
	router, _ := newRouterWith(t, failingStock{}, threeBranches())

	for _, path := range []string{"/api/branches/3/stock", "/api/branches/3/products/1/stock"} {
		response := send(router, http.MethodGet, path, "")

		if response.Code != http.StatusInternalServerError || errorCode(t, response) != utils.CodeInternal {
			t.Errorf("En %s se esperaba 500 INTERNAL_ERROR, pero se obtuvo %d %s", path, response.Code, response.Body.String())
		}
		if strings.Contains(response.Body.String(), "10.0.0.5") {
			t.Errorf("En %s la respuesta muestra el error de la base: %s", path, response.Body.String())
		}
	}
}

// El grupo consumidor suma stock y recibe el disponible que quedó: 10 + 5 - 4 reservadas = 11.
func TestIncrease_Returns200WithAvailable(t *testing.T) {
	router, changes := newRouter(t, threeBranches())

	response := send(router, http.MethodPost, "/api/branches/3/products/1/stock/increase", `{"quantity":5,"reason":"Compra"}`)

	var body stock.StockModel
	json.Unmarshal(response.Body.Bytes(), &body)
	if response.Code != http.StatusOK || body.Quantity != 11 || body.ProductName != "Harina 000" {
		t.Errorf("Se esperaba 200 con 11 disponibles, pero se obtuvo %d %s", response.Code, response.Body.String())
	}
	if changes.Stock[repo.StockKey(1, 3)].Total != 15 || len(*changes.Movements) != 1 {
		t.Errorf("Se esperaba total 15 y un movimiento, pero quedó %+v con %d movimientos", changes.Stock[repo.StockKey(1, 3)], len(*changes.Movements))
	}
}

func TestIncrease_Errors(t *testing.T) {
	router, changes := newRouter(t, threeBranches())
	casos := []struct {
		nombre, path, body string
		status             int
		code               string
	}{
		{"sin motivo", "/api/branches/3/products/1/stock/increase", `{"quantity":5}`, http.StatusBadRequest, utils.CodeInvalidRequest},
		{"cantidad negativa", "/api/branches/3/products/1/stock/increase", `{"quantity":-5,"reason":"x"}`, http.StatusBadRequest, utils.CodeInvalidRequest},
		{"id que no es un número", "/api/branches/3/products/abc/stock/increase", `{"quantity":5,"reason":"x"}`, http.StatusBadRequest, utils.CodeInvalidRequest},
		{"sucursal que no existe", "/api/branches/9/products/1/stock/increase", `{"quantity":5,"reason":"x"}`, http.StatusNotFound, utils.CodeBranchNotFound},
		{"producto que no existe", "/api/branches/3/products/9/stock/increase", `{"quantity":5,"reason":"x"}`, http.StatusNotFound, utils.CodeProductNotFound},
	}
	for _, caso := range casos {
		t.Run(caso.nombre, func(t *testing.T) {
			response := send(router, http.MethodPost, caso.path, caso.body)

			if response.Code != caso.status || errorCode(t, response) != caso.code {
				t.Errorf("Se esperaba %d %s, pero se obtuvo %d %s", caso.status, caso.code, response.Code, response.Body.String())
			}
		})
	}
	if changes.Stock[repo.StockKey(1, 3)].Total != 10 || len(*changes.Movements) != 0 {
		t.Errorf("El stock no tenía que cambiar, pero quedó %+v", changes.Stock[repo.StockKey(1, 3)])
	}
}

func TestGetByBranch_InvalidLowStock_Returns400(t *testing.T) {
	router, _ := newRouter(t, threeBranches())

	response := send(router, http.MethodGet, "/api/branches/3/stock?lowStock=quizas", "")

	if response.Code != http.StatusBadRequest || errorCode(t, response) != utils.CodeInvalidRequest {
		t.Errorf("Se esperaba 400 INVALID_REQUEST, pero se obtuvo %d %s", response.Code, response.Body.String())
	}
}

func TestMovements_Errors(t *testing.T) {
	router, _ := newRouter(t, threeBranches())
	casos := []struct {
		query  string
		status int
		code   string
	}{
		{"/api/branches/3/products/1/movements?page=0", http.StatusBadRequest, utils.CodeInvalidRequest},
		{"/api/branches/3/products/1/movements?size=101", http.StatusBadRequest, utils.CodeInvalidRequest},
		{"/api/branches/3/products/9/movements", http.StatusNotFound, utils.CodeProductNotFound},
	}
	for _, caso := range casos {
		response := send(router, http.MethodGet, caso.query, "")

		if response.Code != caso.status || errorCode(t, response) != caso.code {
			t.Errorf("En %s se esperaba %d %s, pero se obtuvo %d %s", caso.query, caso.status, caso.code, response.Code, response.Body.String())
		}
	}
}

// Sin movimientos la lista viene vacía ([]), no null, con la página pedida.
func TestMovements_EmptyListIsNotNull(t *testing.T) {
	router, _ := newRouter(t, threeBranches())

	response := send(router, http.MethodGet, "/api/branches/2/products/1/movements?page=1&size=10", "")

	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"items":[]`) || !strings.Contains(response.Body.String(), `"size":10`) {
		t.Errorf("Se esperaba 200 con items [] y size 10, pero se obtuvo %d %s", response.Code, response.Body.String())
	}
}
