package branches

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

	"sucursales/logs"
	models "sucursales/models/branches"
	repo "sucursales/repositories/branches"
	services "sucursales/services/branches"
	"sucursales/utils"
)

// failingRepo es una base que no responde, para ver qué recibe el usuario cuando falla MySQL.
type failingRepo struct{}

var errDB = errors.New("dial tcp 10.0.0.5:3306: connection refused")

func (failingRepo) GetAll() ([]models.BranchModel, error)    { return nil, errDB }
func (failingRepo) GetByID(uint) (models.BranchModel, error) { return models.BranchModel{}, errDB }
func (failingRepo) Create(*models.BranchModel) error         { return errDB }
func (failingRepo) Update(models.BranchModel) error          { return errDB }

// newRouter arma las rutas de Sucursales con el service real y el repositorio que se le pase.
func newRouter(t *testing.T, branchesRepo repo.BranchesRepo) *gin.Engine {
	log.SetOutput(io.Discard) // el Store sin base escribe los logs en la consola
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	controller := BranchesController{Service: services.BranchesService{Repo: branchesRepo}, Logs: &logs.Store{}}
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.GET("/api/branches", controller.List)
	router.GET("/api/branches/:branchId", controller.GetByID)
	router.POST("/api/branches", controller.Create)
	router.PUT("/api/branches/:branchId", controller.Update)
	return router
}

// withCentro es un Mock con la sucursal 1.
func withCentro() repo.BranchesMock {
	return repo.BranchesMock{MockDB: map[uint]models.BranchModel{1: {ID: 1, Name: "Córdoba Centro", Address: "San Martín 100"}}}
}

func send(router *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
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

func TestGetByID_Returns200(t *testing.T) {
	router := newRouter(t, withCentro())

	response := send(router, http.MethodGet, "/api/branches/1", "")

	var branch models.BranchModel
	json.Unmarshal(response.Body.Bytes(), &branch)
	if response.Code != http.StatusOK || branch.ID != 1 || branch.Name != "Córdoba Centro" {
		t.Errorf("Se esperaba 200 con Córdoba Centro, pero se obtuvo %d %s", response.Code, response.Body.String())
	}
}

func TestGetByID_Errors(t *testing.T) {
	router := newRouter(t, withCentro())
	casos := []struct {
		path   string
		status int
		code   string
	}{
		{"/api/branches/99", http.StatusNotFound, utils.CodeBranchNotFound},
		{"/api/branches/abc", http.StatusBadRequest, utils.CodeInvalidRequest},
		{"/api/branches/0", http.StatusBadRequest, utils.CodeInvalidRequest},
	}
	for _, caso := range casos {
		response := send(router, http.MethodGet, caso.path, "")

		if response.Code != caso.status || errorCode(t, response) != caso.code {
			t.Errorf("En %s se esperaba %d %s, pero se obtuvo %d %s", caso.path, caso.status, caso.code, response.Code, response.Body.String())
		}
	}
}

func TestCreate_Returns201(t *testing.T) {
	router := newRouter(t, repo.BranchesMock{MockDB: map[uint]models.BranchModel{}})

	response := send(router, http.MethodPost, "/api/branches", `{"name":"Cerro","address":"Rafael Núñez 4000"}`)

	var branch models.BranchModel
	json.Unmarshal(response.Body.Bytes(), &branch)
	if response.Code != http.StatusCreated || branch.ID == 0 || branch.Name != "Cerro" {
		t.Errorf("Se esperaba 201 con la sucursal nueva, pero se obtuvo %d %s", response.Code, response.Body.String())
	}
}

// Sin nombre o con nombre en blanco responde 400: el primero lo frena el binding, el segundo el service.
func TestCreate_InvalidData_Returns400(t *testing.T) {
	router := newRouter(t, repo.BranchesMock{MockDB: map[uint]models.BranchModel{}})

	for _, body := range []string{`{"address":"Sin nombre 1"}`, `{"name":"   ","address":"Sin nombre 1"}`} {
		response := send(router, http.MethodPost, "/api/branches", body)

		if response.Code != http.StatusBadRequest || errorCode(t, response) != utils.CodeInvalidRequest {
			t.Errorf("Con %s se esperaba 400 INVALID_REQUEST, pero se obtuvo %d %s", body, response.Code, response.Body.String())
		}
	}
}

// Modificar una sucursal que no existe responde 404 y no la crea.
func TestUpdate_NotFound_Returns404(t *testing.T) {
	mock := withCentro()
	router := newRouter(t, mock)

	response := send(router, http.MethodPut, "/api/branches/99", `{"name":"Fantasma","address":"No existe 1"}`)

	if response.Code != http.StatusNotFound || errorCode(t, response) != utils.CodeBranchNotFound {
		t.Errorf("Se esperaba 404 BRANCH_NOT_FOUND, pero se obtuvo %d %s", response.Code, response.Body.String())
	}
	if len(mock.MockDB) != 1 {
		t.Errorf("No se tenía que crear ninguna sucursal, pero hay %d", len(mock.MockDB))
	}
}

func TestUpdate_Returns200(t *testing.T) {
	router := newRouter(t, withCentro())

	response := send(router, http.MethodPut, "/api/branches/1", `{"name":"Centro","address":"San Martín 200"}`)

	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "San Martín 200") {
		t.Errorf("Se esperaba 200 con la dirección nueva, pero se obtuvo %d %s", response.Code, response.Body.String())
	}
}

// Si MySQL falla, el usuario recibe 500 con un mensaje genérico, sin el detalle interno del error.
func TestDatabaseError_Returns500WithoutDetails(t *testing.T) {
	router := newRouter(t, failingRepo{})

	for _, response := range []*httptest.ResponseRecorder{
		send(router, http.MethodGet, "/api/branches", ""),
		send(router, http.MethodGet, "/api/branches/1", ""),
	} {
		if response.Code != http.StatusInternalServerError || errorCode(t, response) != utils.CodeInternal {
			t.Errorf("Se esperaba 500 INTERNAL_ERROR, pero se obtuvo %d %s", response.Code, response.Body.String())
		}
		if strings.Contains(response.Body.String(), "10.0.0.5") {
			t.Errorf("La respuesta no tiene que mostrar el error interno, pero trajo %s", response.Body.String())
		}
	}
}
