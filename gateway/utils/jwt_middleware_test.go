package utils

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
)

const testSecret = "clave-solo-para-los-tests"

// signToken firma un token como lo hace Usuarios. branchID en 0 es un director, sin sucursal.
func signToken(t *testing.T, secret, role string, branchID uint, expires time.Time) string {
	t.Helper()
	claims := Claims{UserID: 7, Email: "prueba@volcamelli.com", Role: role,
		RegisteredClaims: jwt.RegisteredClaims{ExpiresAt: jwt.NewNumericDate(expires)}}
	if branchID != 0 {
		claims.BranchID = &branchID
	}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(secret))
	if err != nil {
		t.Fatalf("No se pudo firmar el token: %v", err)
	}
	return token
}

// routerWithRoles arma una ruta protegida como las del gateway, que devuelve lo que dejó el middleware.
func routerWithRoles(t *testing.T, roles ...string) *gin.Engine {
	t.Setenv("JWT_SECRET", testSecret)
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.POST("/api/branches/1/products/1/adjustments", AuthRequired(), RoleRequired(roles...), func(ctx *gin.Context) {
		branchID, _ := ctx.Get("branch_id")
		ctx.JSON(http.StatusOK, gin.H{"user_id": ctx.GetUint("user_id"), "role": ctx.GetString("role"), "branch_id": branchID})
	})
	return router
}

func post(router *gin.Engine, authorization string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, "/api/branches/1/products/1/adjustments", nil)
	if authorization != "" {
		request.Header.Set("Authorization", authorization)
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

func TestAuthRequired_SinToken(t *testing.T) {
	router := routerWithRoles(t, "DIRECTOR", "ADMIN_SUCURSAL")

	response := post(router, "")

	if response.Code != http.StatusUnauthorized || errorCode(t, response) != CodeUnauthorized {
		t.Errorf("Se esperaba 401 UNAUTHORIZED, pero se obtuvo %d %s", response.Code, response.Body.String())
	}
}

// Cualquier token que no sea uno nuestro vigente se rechaza con 401 antes de llegar al servicio.
func TestAuthRequired_TokenInvalido(t *testing.T) {
	router := routerWithRoles(t, "DIRECTOR", "ADMIN_SUCURSAL")
	future := time.Now().Add(time.Hour)

	casos := []struct {
		nombre        string
		authorization string
	}{
		{"sin la palabra Bearer", signToken(t, testSecret, "DIRECTOR", 0, future)},
		{"otro esquema", "Basic " + signToken(t, testSecret, "DIRECTOR", 0, future)},
		{"firmado con otra clave", "Bearer " + signToken(t, "otra-clave", "DIRECTOR", 0, future)},
		{"vencido", "Bearer " + signToken(t, testSecret, "DIRECTOR", 0, time.Now().Add(-time.Minute))},
		{"texto que no es un token", "Bearer cualquier-cosa"},
	}
	for _, caso := range casos {
		t.Run(caso.nombre, func(t *testing.T) {
			response := post(router, caso.authorization)

			if response.Code != http.StatusUnauthorized || errorCode(t, response) != CodeUnauthorized {
				t.Errorf("Se esperaba 401 UNAUTHORIZED, pero se obtuvo %d %s", response.Code, response.Body.String())
			}
		})
	}
}

// Un token sin "alg": "HS256" (por ejemplo "none") no se acepta aunque traiga un rol válido.
func TestAuthRequired_SinFirma(t *testing.T) {
	router := routerWithRoles(t, "DIRECTOR")
	claims := Claims{UserID: 1, Role: "DIRECTOR", RegisteredClaims: jwt.RegisteredClaims{ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour))}}
	token, err := jwt.NewWithClaims(jwt.SigningMethodNone, claims).SignedString(jwt.UnsafeAllowNoneSignatureType)
	if err != nil {
		t.Fatalf("No se pudo armar el token: %v", err)
	}

	response := post(router, "Bearer "+token)

	if response.Code != http.StatusUnauthorized {
		t.Errorf("Se esperaba 401 con un token sin firma, pero se obtuvo %d", response.Code)
	}
}

// Sin JWT_SECRET no se acepta ningún token, en lugar de validar con una clave vacía.
func TestAuthRequired_SinClaveConfigurada(t *testing.T) {
	router := routerWithRoles(t, "DIRECTOR")
	token := signToken(t, testSecret, "DIRECTOR", 0, time.Now().Add(time.Hour))
	t.Setenv("JWT_SECRET", "")

	response := post(router, "Bearer "+token)

	if response.Code != http.StatusUnauthorized {
		t.Errorf("Se esperaba 401 sin JWT_SECRET, pero se obtuvo %d", response.Code)
	}
}

// Los ajustes de stock son del director y del admin de sucursal: el vendedor recibe 403.
func TestRoleRequired_VendedorNoAjustaStock(t *testing.T) {
	router := routerWithRoles(t, "DIRECTOR", "ADMIN_SUCURSAL")

	response := post(router, "Bearer "+signToken(t, testSecret, "VENDEDOR", 1, time.Now().Add(time.Hour)))

	if response.Code != http.StatusForbidden || errorCode(t, response) != CodeForbidden {
		t.Errorf("Se esperaba 403 FORBIDDEN para el vendedor, pero se obtuvo %d %s", response.Code, response.Body.String())
	}
}

// Con un rol permitido el pedido pasa, y el gateway deja el usuario, el rol y la sucursal del token.
func TestRoleRequired_RolPermitido(t *testing.T) {
	router := routerWithRoles(t, "DIRECTOR", "ADMIN_SUCURSAL")

	response := post(router, "Bearer "+signToken(t, testSecret, "ADMIN_SUCURSAL", 2, time.Now().Add(time.Hour)))

	var body struct {
		UserID   uint   `json:"user_id"`
		Role     string `json:"role"`
		BranchID *uint  `json:"branch_id"`
	}
	json.Unmarshal(response.Body.Bytes(), &body)
	if response.Code != http.StatusOK || body.UserID != 7 || body.Role != "ADMIN_SUCURSAL" || body.BranchID == nil || *body.BranchID != 2 {
		t.Errorf("Se esperaba 200 con el usuario 7, ADMIN_SUCURSAL y la sucursal 2, pero se obtuvo %d %s", response.Code, response.Body.String())
	}
}

// El director no tiene sucursal: pasa igual y no queda branch_id.
func TestRoleRequired_DirectorSinSucursal(t *testing.T) {
	router := routerWithRoles(t, "DIRECTOR")

	response := post(router, "Bearer "+signToken(t, testSecret, "DIRECTOR", 0, time.Now().Add(time.Hour)))

	var body struct {
		BranchID *uint `json:"branch_id"`
	}
	json.Unmarshal(response.Body.Bytes(), &body)
	if response.Code != http.StatusOK || body.BranchID != nil {
		t.Errorf("Se esperaba 200 sin sucursal, pero se obtuvo %d %s", response.Code, response.Body.String())
	}
}

// RoleRequired sin AuthRequired antes no deja pasar a nadie.
func TestRoleRequired_SinAutenticar(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.GET("/x", RoleRequired("DIRECTOR"), func(ctx *gin.Context) { ctx.Status(http.StatusOK) })
	response := httptest.NewRecorder()

	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/x", nil))

	if response.Code != http.StatusUnauthorized {
		t.Errorf("Se esperaba 401 sin autenticar, pero se obtuvo %d", response.Code)
	}
}
