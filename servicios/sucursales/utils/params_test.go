package utils

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// get arma una ruta que responde el id que leyó ParseIDParam, o el 400 que ella escribe.
func get(path string) *httptest.ResponseRecorder {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.GET("/api/branches/:branchId", func(ctx *gin.Context) {
		id, err := ParseIDParam(ctx, "branchId")
		if err != nil {
			return
		}
		ctx.JSON(http.StatusOK, gin.H{"id": id})
	})
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
	return response
}

// El id tiene que ser un número mayor a 0 que entre en 32 bits; si no, 400 con el cuerpo de error {code, message}.
func TestParseIDParam(t *testing.T) {
	casos := []struct {
		path   string
		status int
	}{
		{"/api/branches/3", http.StatusOK},
		{"/api/branches/0", http.StatusBadRequest},
		{"/api/branches/-1", http.StatusBadRequest},
		{"/api/branches/abc", http.StatusBadRequest},
		{"/api/branches/99999999999", http.StatusBadRequest},
	}
	for _, caso := range casos {
		response := get(caso.path)

		if response.Code != caso.status {
			t.Errorf("En %s se esperaba %d, pero se obtuvo %d %s", caso.path, caso.status, response.Code, response.Body.String())
		}
		if caso.status == http.StatusBadRequest &&
			(!strings.Contains(response.Body.String(), `"code":"`+CodeInvalidRequest+`"`) || !strings.Contains(response.Body.String(), `"message":`)) {
			t.Errorf("En %s se esperaba el cuerpo {code: %s, message}, pero se obtuvo %s", caso.path, CodeInvalidRequest, response.Body.String())
		}
	}
	if response := get("/api/branches/3"); !strings.Contains(response.Body.String(), `"id":3`) {
		t.Errorf("Se esperaba el id 3, pero se obtuvo %s", response.Body.String())
	}
}
