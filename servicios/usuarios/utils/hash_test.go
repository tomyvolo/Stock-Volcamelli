package utils

import (
	"strings"
	"testing"
)

// El hash es bcrypt, no contiene la contraseña y se puede comprobar.
func TestHashPassword_Bcrypt(t *testing.T) {
	hash, err := HashPassword("clave-correcta")

	if err != nil {
		t.Fatalf("No se esperaba un error, pero falló: %v", err)
	}
	if !strings.HasPrefix(hash, "$2a$12$") || strings.Contains(hash, "clave-correcta") {
		t.Errorf("Se esperaba un hash bcrypt de costo 12 sin la contraseña, pero se obtuvo %q", hash)
	}
	if !CheckPassword("clave-correcta", hash) {
		t.Errorf("La contraseña correcta tenía que coincidir con su hash")
	}
	if CheckPassword("otra-clave", hash) {
		t.Errorf("Una contraseña distinta no tenía que coincidir")
	}
}

// La misma contraseña da hashes distintos (bcrypt usa una sal al azar), así no se ve quién comparte contraseña.
func TestHashPassword_SalDistinta(t *testing.T) {
	first, _ := HashPassword("clave-correcta")
	second, _ := HashPassword("clave-correcta")

	if first == second {
		t.Errorf("Se esperaban dos hashes distintos para la misma contraseña, pero dieron igual")
	}
}

func TestCheckPassword_HashInvalido(t *testing.T) {
	if CheckPassword("clave-correcta", "no-es-un-hash") {
		t.Errorf("Con un hash inválido no tenía que coincidir")
	}
}
