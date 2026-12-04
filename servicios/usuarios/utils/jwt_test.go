package utils

import (
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const testSecret = "clave-solo-para-los-tests"

func parse(t *testing.T, token string) *Claims {
	t.Helper()
	claims := &Claims{}
	_, err := jwt.ParseWithClaims(token, claims, func(*jwt.Token) (interface{}, error) { return []byte(testSecret), nil })
	if err != nil {
		t.Fatalf("El token no es válido: %v", err)
	}
	return claims
}

// El token lleva el usuario, el rol y la sucursal que lee el gateway, firmado con HS256.
func TestGenerateJWT_Datos(t *testing.T) {
	t.Setenv("JWT_SECRET", testSecret)
	t.Setenv("JWT_EXPIRES_HOURS", "")
	branch := uint(2)

	token, err := GenerateJWT(5, "admin@volcamelli.com", "ADMIN_SUCURSAL", &branch)
	if err != nil {
		t.Fatalf("No se esperaba un error, pero falló: %v", err)
	}

	claims := parse(t, token)
	if claims.UserID != 5 || claims.Email != "admin@volcamelli.com" || claims.Role != "ADMIN_SUCURSAL" || claims.BranchID == nil || *claims.BranchID != 2 {
		t.Errorf("El token no tiene los datos del usuario: %+v", claims)
	}
	if venceEn := time.Until(claims.ExpiresAt.Time); venceEn < 59*time.Minute || venceEn > time.Hour {
		t.Errorf("Se esperaba que venza en 1 hora, pero vence en %v", venceEn)
	}
}

// El director no tiene sucursal: el token lleva branch_id en null.
func TestGenerateJWT_DirectorSinSucursal(t *testing.T) {
	t.Setenv("JWT_SECRET", testSecret)

	token, _ := GenerateJWT(1, "director@volcamelli.com", "DIRECTOR", nil)

	if claims := parse(t, token); claims.BranchID != nil {
		t.Errorf("Se esperaba el director sin sucursal, pero tiene %d", *claims.BranchID)
	}
}

func TestGenerateJWT_SinClave(t *testing.T) {
	t.Setenv("JWT_SECRET", "")

	if _, err := GenerateJWT(1, "director@volcamelli.com", "DIRECTOR", nil); err == nil {
		t.Errorf("Sin JWT_SECRET se esperaba un error, para no firmar con una clave vacía")
	}
}

// JWT_EXPIRES_HOURS cambia la duración; si no es un número mayor a 0, queda en 1 hora.
func TestTokenHours(t *testing.T) {
	casos := map[string]int{"": 1, "8": 8, "0": 1, "-3": 1, "abc": 1}
	for valor, esperado := range casos {
		t.Setenv("JWT_EXPIRES_HOURS", valor)

		if horas := TokenHours(); horas != esperado {
			t.Errorf("Con JWT_EXPIRES_HOURS=%q se esperaban %d horas, pero se obtuvo %d", valor, esperado, horas)
		}
	}
}
