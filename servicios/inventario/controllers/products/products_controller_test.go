package products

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
	"inventario/models/products"
	repo "inventario/repositories/products"
	services "inventario/services/products"
	"inventario/utils"
)

// publisherMock anota qué productos se avisaron a la búsqueda.
type publisherMock struct{ published *[]uint }

func (p publisherMock) ProductUpdated(productID uint, trackID string) {
	*p.published = append(*p.published, productID)
}

// newRouter arma las rutas de productos con el service real, el Mock de MySQL y el de Solr.
// Hay dos productos y el índice de búsqueda tiene la Harina 000.
func newRouter(t *testing.T, search repo.SearchMock) (*gin.Engine, *[]uint) {
	return newRouterWith(t, repo.ProductsMock{MockDB: []products.ProductModel{{ID: 1, Name: "Harina 000"}, {ID: 2, Name: "Azúcar"}}}, search)
}

// newRouterWith es newRouter con el repositorio de productos que pida el test.
func newRouterWith(t *testing.T, productsRepo repo.ProductsRepo, search repo.SearchMock) (*gin.Engine, *[]uint) {
	log.SetOutput(io.Discard) // el Store sin base escribe los logs en la consola
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	published := &[]uint{}
	service := services.ProductsService{
		Repo:      productsRepo,
		Search:    search,
		Publisher: publisherMock{published: published},
	}
	controller := ProductsController{Service: service, Logs: &logs.Store{}}

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.GET("/api/products", controller.List)
	router.GET("/api/products/search", controller.Search)
	router.GET("/api/products/:productId", controller.GetByID)
	router.POST("/api/products", controller.Create)
	router.PUT("/api/products/:productId", controller.Update)
	return router, published
}

// failingProducts simula que el MySQL de Inventario no responde.
type failingProducts struct{}

var errDB = errors.New("dial tcp 10.0.0.5:3306: connection refused")

func (failingProducts) GetProducts(page, size int) (products.ProductListResult, error) {
	return products.ProductListResult{}, errDB
}

func (failingProducts) GetProductByID(id uint) (products.ProductModel, error) {
	return products.ProductModel{}, errDB
}

func (failingProducts) CreateProduct(product *products.ProductModel) error {
	return errDB
}

func (failingProducts) UpdateProduct(product products.ProductModel) error {
	return errDB
}

func withHarina() repo.SearchMock {
	return repo.SearchMock{Indexed: map[uint]products.ProductModel{1: {ID: 1, Name: "Harina 000"}}}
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

func TestList_Returns200WithPage(t *testing.T) {
	router, _ := newRouter(t, withHarina())

	response := send(router, http.MethodGet, "/api/products?page=1&size=1", "")

	var body struct {
		Items []products.ProductModel `json:"items"`
		Page  int                     `json:"page"`
		Size  int                     `json:"size"`
		Total int64                   `json:"total"`
	}
	json.Unmarshal(response.Body.Bytes(), &body)
	if response.Code != http.StatusOK || len(body.Items) != 1 || body.Page != 1 || body.Size != 1 || body.Total != 2 {
		t.Errorf("Se esperaba 200 con 1 producto de 2, pero se obtuvo %d %s", response.Code, response.Body.String())
	}
}

func TestList_InvalidPagination_Returns400(t *testing.T) {
	router, _ := newRouter(t, withHarina())

	for _, query := range []string{"page=0", "page=abc", "size=0", "size=101"} {
		response := send(router, http.MethodGet, "/api/products?"+query, "")

		if response.Code != http.StatusBadRequest || errorCode(t, response) != utils.CodeInvalidRequest {
			t.Errorf("Con %s se esperaba 400 INVALID_REQUEST, pero se obtuvo %d", query, response.Code)
		}
	}
}

func TestGetByID_Returns200(t *testing.T) {
	router, _ := newRouter(t, withHarina())

	response := send(router, http.MethodGet, "/api/products/2", "")

	var product products.ProductModel
	json.Unmarshal(response.Body.Bytes(), &product)
	if response.Code != http.StatusOK || product.ID != 2 || product.Name != "Azúcar" {
		t.Errorf("Se esperaba 200 con el Azúcar, pero se obtuvo %d %s", response.Code, response.Body.String())
	}
}

func TestGetByID_Errors(t *testing.T) {
	router, _ := newRouter(t, withHarina())

	notFound := send(router, http.MethodGet, "/api/products/99", "")
	invalid := send(router, http.MethodGet, "/api/products/abc", "")

	if notFound.Code != http.StatusNotFound || errorCode(t, notFound) != utils.CodeProductNotFound {
		t.Errorf("Se esperaba 404 PRODUCT_NOT_FOUND, pero se obtuvo %d %s", notFound.Code, notFound.Body.String())
	}
	if invalid.Code != http.StatusBadRequest {
		t.Errorf("Se esperaba 400 con un id que no es un número, pero se obtuvo %d", invalid.Code)
	}
}

func TestSearch_Returns200(t *testing.T) {
	router, _ := newRouter(t, withHarina())

	response := send(router, http.MethodGet, "/api/products/search?q=harina", "")

	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "Harina 000") {
		t.Errorf("Se esperaba 200 con la Harina 000, pero se obtuvo %d %s", response.Code, response.Body.String())
	}
}

func TestSearch_InvalidQuery_Returns400(t *testing.T) {
	router, _ := newRouter(t, withHarina())

	for _, query := range []string{"", "q=", "q=%20%20", "q=harina&sort=precio"} {
		response := send(router, http.MethodGet, "/api/products/search?"+query, "")

		if response.Code != http.StatusBadRequest || errorCode(t, response) != utils.CodeInvalidRequest {
			t.Errorf("Con %q se esperaba 400 INVALID_REQUEST, pero se obtuvo %d", query, response.Code)
		}
	}
}

// Si Solr no responde, la búsqueda devuelve 502 y no una lista vacía, que parecería que no hay productos.
func TestSearch_SolrDown_Returns502(t *testing.T) {
	router, _ := newRouter(t, repo.SearchMock{Err: errors.New("Solr no responde")})

	response := send(router, http.MethodGet, "/api/products/search?q=harina", "")

	if response.Code != http.StatusBadGateway || errorCode(t, response) != utils.CodeServiceUnavailable {
		t.Errorf("Se esperaba 502 SERVICE_UNAVAILABLE, pero se obtuvo %d %s", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), "results") {
		t.Errorf("No tenía que responder una lista, pero respondió %s", response.Body.String())
	}
}

// El alta responde 201 y avisa a la búsqueda del producto nuevo.
func TestCreate_Returns201AndPublishes(t *testing.T) {
	router, published := newRouter(t, withHarina())

	response := send(router, http.MethodPost, "/api/products", `{"name":"Polenta","description":"Paquete de 500 g"}`)

	var product products.ProductModel
	json.Unmarshal(response.Body.Bytes(), &product)
	if response.Code != http.StatusCreated || product.ID == 0 || product.Name != "Polenta" {
		t.Fatalf("Se esperaba 201 con el producto nuevo, pero se obtuvo %d %s", response.Code, response.Body.String())
	}
	if len(*published) != 1 || (*published)[0] != product.ID {
		t.Errorf("Se esperaba avisar el producto %d a la búsqueda, pero se avisó %v", product.ID, *published)
	}
}

func TestCreate_InvalidName_Returns400(t *testing.T) {
	router, published := newRouter(t, withHarina())

	for _, body := range []string{`{"description":"Sin nombre"}`, `{"name":"   "}`} {
		response := send(router, http.MethodPost, "/api/products", body)

		if response.Code != http.StatusBadRequest || errorCode(t, response) != utils.CodeInvalidRequest {
			t.Errorf("Con %s se esperaba 400 INVALID_REQUEST, pero se obtuvo %d %s", body, response.Code, response.Body.String())
		}
	}
	if len(*published) != 0 {
		t.Errorf("No se tenía que avisar nada a la búsqueda, pero se avisó %v", *published)
	}
}

// La modificación responde 200 con el producto como quedó y avisa a la búsqueda.
func TestUpdate_Returns200AndPublishes(t *testing.T) {
	router, published := newRouter(t, withHarina())

	response := send(router, http.MethodPut, "/api/products/2", `{"name":"  Azúcar común ","description":"Paquete de 1 kg"}`)

	var product products.ProductModel
	json.Unmarshal(response.Body.Bytes(), &product)
	if response.Code != http.StatusOK || product.ID != 2 || product.Name != "Azúcar común" || product.Description != "Paquete de 1 kg" {
		t.Fatalf("Se esperaba 200 con el producto modificado y sin espacios de más, pero se obtuvo %d %s", response.Code, response.Body.String())
	}
	if len(*published) != 1 || (*published)[0] != 2 {
		t.Errorf("Se esperaba avisar el producto 2 a la búsqueda, pero se avisó %v", *published)
	}
}

func TestUpdate_InvalidRequest_Returns400(t *testing.T) {
	router, published := newRouter(t, withHarina())
	casos := map[string]struct{ path, body string }{
		"sin nombre":             {"/api/products/2", `{"description":"Sin nombre"}`},
		"nombre en blanco":       {"/api/products/2", `{"name":"   "}`},
		"id que no es un número": {"/api/products/abc", `{"name":"Azúcar"}`},
	}
	for nombre, caso := range casos {
		t.Run(nombre, func(t *testing.T) {
			response := send(router, http.MethodPut, caso.path, caso.body)

			if response.Code != http.StatusBadRequest || errorCode(t, response) != utils.CodeInvalidRequest {
				t.Errorf("Se esperaba 400 INVALID_REQUEST, pero se obtuvo %d %s", response.Code, response.Body.String())
			}
		})
	}
	if len(*published) != 0 {
		t.Errorf("No se tenía que avisar nada a la búsqueda, pero se avisó %v", *published)
	}
}

// Si MySQL no responde, cada operación responde 500 sin el detalle del error, que tiene datos internos.
func TestDBError_Returns500(t *testing.T) {
	router, published := newRouterWith(t, failingProducts{}, withHarina())
	casos := []struct{ method, path, body string }{
		{http.MethodGet, "/api/products", ""},
		{http.MethodGet, "/api/products/1", ""},
		{http.MethodPost, "/api/products", `{"name":"Polenta"}`},
		{http.MethodPut, "/api/products/1", `{"name":"Harina 0000"}`},
	}
	for _, caso := range casos {
		response := send(router, caso.method, caso.path, caso.body)

		if response.Code != http.StatusInternalServerError || errorCode(t, response) != utils.CodeInternal {
			t.Errorf("En %s %s se esperaba 500 INTERNAL_ERROR, pero se obtuvo %d %s", caso.method, caso.path, response.Code, response.Body.String())
		}
		if strings.Contains(response.Body.String(), "10.0.0.5") {
			t.Errorf("En %s %s la respuesta muestra el error de la base: %s", caso.method, caso.path, response.Body.String())
		}
	}
	if len(*published) != 0 {
		t.Errorf("No se tenía que avisar nada a la búsqueda, pero se avisó %v", *published)
	}
}

func TestUpdate_NotFound_Returns404(t *testing.T) {
	router, published := newRouter(t, withHarina())

	response := send(router, http.MethodPut, "/api/products/99", `{"name":"Fantasma"}`)

	if response.Code != http.StatusNotFound || errorCode(t, response) != utils.CodeProductNotFound {
		t.Errorf("Se esperaba 404 PRODUCT_NOT_FOUND, pero se obtuvo %d %s", response.Code, response.Body.String())
	}
	if len(*published) != 0 {
		t.Errorf("No se tenía que avisar nada a la búsqueda, pero se avisó %v", *published)
	}
}
