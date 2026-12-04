package reservations

import (
	"encoding/json"
	"fmt"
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
	productsRepo "inventario/repositories/products"
	stockRepo "inventario/repositories/stock"
	services "inventario/services/reservations"
	"inventario/utils"
)

// newRouter arma las rutas /internal con el service real y los Mocks. El producto 1 tiene 10 unidades en la sucursal 1.
func newRouter(t *testing.T) (*gin.Engine, stockRepo.StockChangesMock) {
	log.SetOutput(io.Discard) // el Store sin base escribe los logs en la consola
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	mock := stockRepo.StockChangesMock{
		Stock:           map[string]stock.StockRow{stockRepo.StockKey(1, 1): {ProductID: 1, BranchID: 1, Total: 10}},
		Reservations:    map[string]reservations.ReservationModel{},
		Movements:       &[]movements.MovementModel{},
		ProcessedEvents: map[string]bool{},
	}
	service := services.ReservationsService{Repo: mock, ProductsRepo: productsRepo.ProductsMock{MockDB: []products.ProductModel{{ID: 1, Name: "Harina 000"}}}}
	controller := ReservationsController{Service: service, Logs: &logs.Store{}}

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.POST("/internal/reservations", controller.Reserve)
	router.POST("/internal/reservations/:transferId/release", controller.Release)
	return router, mock
}

func send(router *gin.Engine, path, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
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

// reserveBody es el pedido de Transferencias para reservar de la sucursal 1 a la 2.
func reserveBody(transferID string, productID uint, quantity int) string {
	return fmt.Sprintf(`{"transferId":%q,"productId":%d,"originBranchId":1,"destinationBranchId":2,"quantity":%d}`, transferID, productID, quantity)
}

// Reservar dos veces la misma transferencia responde la misma reserva y no reserva el doble (idempotencia).
func TestReserve_SameTransferTwice_Returns200Once(t *testing.T) {
	router, mock := newRouter(t)

	first := send(router, "/internal/reservations", reserveBody("t-1", 1, 4))
	second := send(router, "/internal/reservations", reserveBody("t-1", 1, 4))

	if first.Code != http.StatusOK || second.Code != http.StatusOK {
		t.Fatalf("Se esperaban dos 200, pero se obtuvo %d y %d (%s)", first.Code, second.Code, second.Body.String())
	}
	if reserved := mock.Stock[stockRepo.StockKey(1, 1)].Reserved; reserved != 4 {
		t.Errorf("Se esperaban 4 reservadas, pero hay %d", reserved)
	}
}

func TestReserve_Errors(t *testing.T) {
	router, _ := newRouter(t)
	casos := []struct {
		nombre, body string
		status       int
		code         string
	}{
		{"sin transferId", `{"productId":1,"originBranchId":1,"destinationBranchId":2,"quantity":4}`, http.StatusBadRequest, utils.CodeInvalidRequest},
		{"cantidad negativa", reserveBody("t-2", 1, -4), http.StatusBadRequest, utils.CodeInvalidRequest},
		{"producto que no existe", reserveBody("t-3", 9, 4), http.StatusNotFound, utils.CodeProductNotFound},
		{"más de lo disponible", reserveBody("t-4", 1, 11), http.StatusConflict, utils.CodeInsufficientStock},
	}
	for _, caso := range casos {
		t.Run(caso.nombre, func(t *testing.T) {
			response := send(router, "/internal/reservations", caso.body)

			if response.Code != caso.status || errorCode(t, response) != caso.code {
				t.Errorf("Se esperaba %d %s, pero se obtuvo %d %s", caso.status, caso.code, response.Code, response.Body.String())
			}
		})
	}
}

// Una reserva liberada no se vuelve a tomar si llega tarde el pedido de reservar (409).
func TestReserve_AfterRelease_Returns409(t *testing.T) {
	router, mock := newRouter(t)
	send(router, "/internal/reservations", reserveBody("t-5", 1, 4))

	release := send(router, "/internal/reservations/t-5/release", "")
	again := send(router, "/internal/reservations", reserveBody("t-5", 1, 4))

	if release.Code != http.StatusOK {
		t.Fatalf("Se esperaba liberar con 200, pero se obtuvo %d %s", release.Code, release.Body.String())
	}
	if again.Code != http.StatusConflict || errorCode(t, again) != utils.CodeReservationReleased {
		t.Errorf("Se esperaba 409 RESERVATION_RELEASED, pero se obtuvo %d %s", again.Code, again.Body.String())
	}
	if reserved := mock.Stock[stockRepo.StockKey(1, 1)].Reserved; reserved != 0 {
		t.Errorf("Se esperaban 0 reservadas, pero hay %d", reserved)
	}
}

// Una reserva confirmada (el traslado se completó) ya no se puede liberar.
func TestRelease_Confirmed_Returns409(t *testing.T) {
	router, mock := newRouter(t)
	mock.Reservations["t-6"] = reservations.ReservationModel{TransferID: "t-6", ProductID: 1, OriginBranchID: 1, DestinationBranchID: 2, Quantity: 4, Status: reservations.StatusConfirmed}

	response := send(router, "/internal/reservations/t-6/release", "")

	if response.Code != http.StatusConflict || errorCode(t, response) != utils.CodeReservationConfirmed {
		t.Errorf("Se esperaba 409 RESERVATION_CONFIRMED, pero se obtuvo %d %s", response.Code, response.Body.String())
	}
}
