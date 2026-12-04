package users

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"

	"usuarios/logs"
	"usuarios/models/users"
	repo "usuarios/repositories/users"
	services "usuarios/services/users"
	"usuarios/utils"
)

// El hash bcrypt tarda, así que se calcula una sola vez para todos los tests.
var (
	hashOnce sync.Once
	hash     string
	hashErr  error
)

// newRouter arma las rutas de Usuarios con el service real y el Mock en lugar de MySQL. Hay un director (1)
// y un vendedor de la sucursal 1 (3), los dos con la contraseña "clave-correcta".
func newRouter(t *testing.T) *gin.Engine {
	t.Setenv("JWT_SECRET", "clave-solo-para-los-tests")
	t.Setenv("JWT_EXPIRES_HOURS", "")
	log.SetOutput(io.Discard) // el Store sin base escribe los logs en la consola
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	hashOnce.Do(func() { hash, hashErr = utils.HashPassword("clave-correcta") })
	if hashErr != nil {
		t.Fatalf("No se pudo generar el hash: %v", hashErr)
	}
	branch := uint(1)
	mockRepo := repo.UsersMock{MockDB: map[string]users.UserModel{
		"director@volcamelli.com": {ID: 1, Name: "Director", Email: "director@volcamelli.com", PasswordHash: hash, Role: "DIRECTOR"},
		"vendedor@volcamelli.com": {ID: 3, Name: "Vendedor", Email: "vendedor@volcamelli.com", PasswordHash: hash, Role: "VENDEDOR", BranchID: &branch},
	}}
	controller := UsersController{Service: services.UsersService{Repo: mockRepo}, Logs: &logs.Store{}}

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.POST("/api/auth/login", controller.Login)
	router.GET("/api/users", controller.List)
	router.POST("/api/create-users", controller.Create)
	router.PUT("/api/users/:userId", controller.Update)
	router.DELETE("/api/users/:userId", controller.Delete)
	return router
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

// errorCode devuelve el code del cuerpo de error del contrato.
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

func TestLogin_Returns200WithToken(t *testing.T) {
	router := newRouter(t)

	response := send(router, http.MethodPost, "/api/auth/login", `{"email":"vendedor@volcamelli.com","password":"clave-correcta"}`)

	var body struct {
		Token     string `json:"token"`
		ExpiresIn int    `json:"expiresIn"`
	}
	json.Unmarshal(response.Body.Bytes(), &body)
	if response.Code != http.StatusOK || body.Token == "" || body.ExpiresIn != 3600 {
		t.Errorf("Se esperaba 200 con el token y expiresIn 3600, pero se obtuvo %d %s", response.Code, response.Body.String())
	}
}

// La contraseña incorrecta y el email que no existe responden lo mismo, para no revelar qué emails hay.
func TestLogin_WrongCredentials_Returns401(t *testing.T) {
	router := newRouter(t)

	wrongPassword := send(router, http.MethodPost, "/api/auth/login", `{"email":"vendedor@volcamelli.com","password":"otra-clave"}`)
	unknownEmail := send(router, http.MethodPost, "/api/auth/login", `{"email":"nadie@volcamelli.com","password":"clave-correcta"}`)

	for _, response := range []*httptest.ResponseRecorder{wrongPassword, unknownEmail} {
		if response.Code != http.StatusUnauthorized || errorCode(t, response) != utils.CodeInvalidCredentials {
			t.Errorf("Se esperaba 401 INVALID_CREDENTIALS, pero se obtuvo %d %s", response.Code, response.Body.String())
		}
	}
	if wrongPassword.Body.String() != unknownEmail.Body.String() {
		t.Errorf("Se esperaba la misma respuesta en los dos casos, pero se obtuvo %s y %s", wrongPassword.Body.String(), unknownEmail.Body.String())
	}
}

func TestLogin_InvalidBody_Returns400(t *testing.T) {
	router := newRouter(t)

	for _, body := range []string{`{"email":"vendedor@volcamelli.com"}`, `{"email":"no-es-un-email","password":"x"}`, `no es JSON`} {
		response := send(router, http.MethodPost, "/api/auth/login", body)

		if response.Code != http.StatusBadRequest || errorCode(t, response) != utils.CodeInvalidRequest {
			t.Errorf("Con %s se esperaba 400 INVALID_REQUEST, pero se obtuvo %d", body, response.Code)
		}
	}
}

// El alta responde 201 con los datos del usuario y nunca devuelve la contraseña ni su hash.
func TestCreate_Returns201WithoutPassword(t *testing.T) {
	router := newRouter(t)

	response := send(router, http.MethodPost, "/api/create-users",
		`{"name":"Nuevo","email":"nuevo@volcamelli.com","password":"secreta1","role":"VENDEDOR","branchId":2}`,
		"X-User-Role", "DIRECTOR")

	if response.Code != http.StatusCreated {
		t.Fatalf("Se esperaba 201, pero se obtuvo %d %s", response.Code, response.Body.String())
	}
	if body := response.Body.String(); strings.Contains(body, "secreta1") || strings.Contains(body, "$2a$") || strings.Contains(strings.ToLower(body), "password") {
		t.Errorf("La respuesta no tiene que traer la contraseña ni el hash, pero trajo %s", body)
	}
}

// Quién crea a quién lo decide el rol que manda el gateway: el admin no crea admins (403).
func TestCreate_NotAllowed_Returns403(t *testing.T) {
	router := newRouter(t)

	response := send(router, http.MethodPost, "/api/create-users",
		`{"name":"Otro admin","email":"admin2@volcamelli.com","password":"secreta1","role":"ADMIN_SUCURSAL","branchId":1}`,
		"X-User-Role", "ADMIN_SUCURSAL", "X-User-Branch", "1")

	if response.Code != http.StatusForbidden || errorCode(t, response) != utils.CodeForbidden {
		t.Errorf("Se esperaba 403 FORBIDDEN, pero se obtuvo %d %s", response.Code, response.Body.String())
	}
}

func TestCreate_EmailTaken_Returns409(t *testing.T) {
	router := newRouter(t)

	response := send(router, http.MethodPost, "/api/create-users",
		`{"name":"Repetido","email":"vendedor@volcamelli.com","password":"secreta1","role":"VENDEDOR","branchId":1}`,
		"X-User-Role", "DIRECTOR")

	if response.Code != http.StatusConflict || errorCode(t, response) != utils.CodeEmailTaken {
		t.Errorf("Se esperaba 409 EMAIL_TAKEN, pero se obtuvo %d %s", response.Code, response.Body.String())
	}
}

// Los datos inválidos se rechazan con 400: contraseña corta, rol que no existe y vendedor sin sucursal.
func TestCreate_InvalidData_Returns400(t *testing.T) {
	router := newRouter(t)
	casos := map[string]string{
		"contraseña corta":      `{"name":"A","email":"a@volcamelli.com","password":"123","role":"VENDEDOR","branchId":1}`,
		"rol que no existe":     `{"name":"A","email":"a@volcamelli.com","password":"secreta1","role":"GERENTE","branchId":1}`,
		"vendedor sin sucursal": `{"name":"A","email":"a@volcamelli.com","password":"secreta1","role":"VENDEDOR"}`,
	}
	for nombre, body := range casos {
		t.Run(nombre, func(t *testing.T) {
			response := send(router, http.MethodPost, "/api/create-users", body, "X-User-Role", "DIRECTOR")

			if response.Code != http.StatusBadRequest || errorCode(t, response) != utils.CodeInvalidRequest {
				t.Errorf("Se esperaba 400 INVALID_REQUEST, pero se obtuvo %d %s", response.Code, response.Body.String())
			}
		})
	}
}

func TestList_InvalidBranch_Returns400(t *testing.T) {
	router := newRouter(t)

	for _, query := range []string{"abc", "0"} {
		response := send(router, http.MethodGet, "/api/users?branchId="+query, "")

		if response.Code != http.StatusBadRequest {
			t.Errorf("Con branchId=%s se esperaba 400, pero se obtuvo %d", query, response.Code)
		}
	}
}

func TestList_Returns200WithoutPasswords(t *testing.T) {
	router := newRouter(t)

	response := send(router, http.MethodGet, "/api/users?branchId=1", "")

	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "vendedor@volcamelli.com") || strings.Contains(response.Body.String(), "$2a$") {
		t.Errorf("Se esperaba 200 con el vendedor y sin hashes, pero se obtuvo %d %s", response.Code, response.Body.String())
	}
}

func TestUpdate_Errors(t *testing.T) {
	router := newRouter(t)
	casos := []struct {
		nombre, path, body string
		status             int
		code               string
	}{
		{"id que no es un número", "/api/users/abc", `{"role":"VENDEDOR","branchId":1}`, http.StatusBadRequest, utils.CodeInvalidRequest},
		{"usuario que no existe", "/api/users/99", `{"role":"VENDEDOR","branchId":1}`, http.StatusNotFound, utils.CodeUserNotFound},
		{"director con sucursal", "/api/users/3", `{"role":"DIRECTOR","branchId":1}`, http.StatusBadRequest, utils.CodeInvalidRequest},
	}
	for _, caso := range casos {
		t.Run(caso.nombre, func(t *testing.T) {
			response := send(router, http.MethodPut, caso.path, caso.body)

			if response.Code != caso.status || errorCode(t, response) != caso.code {
				t.Errorf("Se esperaba %d %s, pero se obtuvo %d %s", caso.status, caso.code, response.Code, response.Body.String())
			}
		})
	}
}

func TestDelete_Returns204(t *testing.T) {
	router := newRouter(t)

	response := send(router, http.MethodDelete, "/api/users/3", "", "X-User-ID", "1")
	again := send(router, http.MethodDelete, "/api/users/3", "", "X-User-ID", "1")

	if response.Code != http.StatusNoContent || again.Code != http.StatusNotFound {
		t.Errorf("Se esperaba 204 y después 404, pero se obtuvo %d y %d", response.Code, again.Code)
	}
}

// El director no puede borrarse a sí mismo: quién pide llega en X-User-ID.
func TestDelete_Self_Returns400(t *testing.T) {
	router := newRouter(t)

	response := send(router, http.MethodDelete, "/api/users/1", "", "X-User-ID", "1")

	if response.Code != http.StatusBadRequest || errorCode(t, response) != utils.CodeInvalidRequest {
		t.Errorf("Se esperaba 400 INVALID_REQUEST, pero se obtuvo %d %s", response.Code, response.Body.String())
	}
}
