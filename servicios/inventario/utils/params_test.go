package utils

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// get arma una ruta que responde lo que leyó ParseIDParam o ParsePagination, o el 400 que ellas escriben.
func get(path string) *httptest.ResponseRecorder {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.GET("/api/products/:productId", func(ctx *gin.Context) {
		id, err := ParseIDParam(ctx, "productId")
		if err != nil {
			return
		}
		ctx.JSON(http.StatusOK, gin.H{"id": id})
	})
	router.GET("/api/products", func(ctx *gin.Context) {
		page, size, err := ParsePagination(ctx)
		if err != nil {
			return
		}
		ctx.JSON(http.StatusOK, gin.H{"page": page, "size": size})
	})
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
	return response
}

// El id tiene que ser un número mayor a 0 que entre en 32 bits; si no, 400 INVALID_REQUEST.
func TestParseIDParam(t *testing.T) {
	casos := []struct {
		path   string
		status int
	}{
		{"/api/products/7", http.StatusOK},
		{"/api/products/0", http.StatusBadRequest},
		{"/api/products/-3", http.StatusBadRequest},
		{"/api/products/abc", http.StatusBadRequest},
		{"/api/products/99999999999", http.StatusBadRequest},
	}
	for _, caso := range casos {
		response := get(caso.path)

		if response.Code != caso.status {
			t.Errorf("En %s se esperaba %d, pero se obtuvo %d %s", caso.path, caso.status, response.Code, response.Body.String())
		}
		if caso.status == http.StatusBadRequest && !strings.Contains(response.Body.String(), CodeInvalidRequest) {
			t.Errorf("En %s se esperaba el código %s, pero se obtuvo %s", caso.path, CodeInvalidRequest, response.Body.String())
		}
	}
	if response := get("/api/products/7"); !strings.Contains(response.Body.String(), `"id":7`) {
		t.Errorf("Se esperaba el id 7, pero se obtuvo %s", response.Body.String())
	}
}

// Sin parámetros, la página es 1 y el tamaño 20. page tiene que ser mayor a 0 y size estar entre 1 y 100.
func TestParsePagination(t *testing.T) {
	casos := []struct {
		query      string
		status     int
		page, size int
	}{
		{"", http.StatusOK, 1, 20},
		{"?page=3&size=50", http.StatusOK, 3, 50},
		{"?page=0", http.StatusBadRequest, 0, 0},
		{"?page=abc", http.StatusBadRequest, 0, 0},
		{"?page=99999999999", http.StatusBadRequest, 0, 0},
		{"?size=0", http.StatusBadRequest, 0, 0},
		{"?size=101", http.StatusBadRequest, 0, 0},
		{"?size=abc", http.StatusBadRequest, 0, 0},
	}
	for _, caso := range casos {
		response := get("/api/products" + caso.query)

		if response.Code != caso.status {
			t.Errorf("Con %q se esperaba %d, pero se obtuvo %d %s", caso.query, caso.status, response.Code, response.Body.String())
			continue
		}
		if caso.status != http.StatusOK {
			continue
		}
		var body struct{ Page, Size int }
		json.Unmarshal(response.Body.Bytes(), &body)
		if body.Page != caso.page || body.Size != caso.size {
			t.Errorf("Con %q se esperaba página %d y tamaño %d, pero se obtuvo %s", caso.query, caso.page, caso.size, response.Body.String())
		}
	}
}
