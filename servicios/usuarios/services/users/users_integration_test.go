package users

// Tests de integración contra el MySQL de Usuarios. Los unitarios usan un mock en memoria, que no prueba lo
// que hace la base: el índice único del email cuando dos altas llegan a la vez, la sucursal que queda en NULL
// ni la contraseña guardada con bcrypt.
//
// Necesitan el sistema levantado y la variable USUARIOS_TEST_DSN (el comando está en docs/TESTS.md). Sin ella
// se saltean. Crean usuarios con el email integracion-...@prueba.local y los borran al terminar.

import (
	"errors"
	"os"
	"strings"
	"sync"
	"testing"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"usuarios/models/users"
	repo "usuarios/repositories/users"
	"usuarios/utils"
)

// El director de los datos de prueba. Es quien pide las altas y las bajas.
const directorID = 1

// conMySQL arma el service contra el MySQL real, sin la caché, para probar lo que queda guardado en la base.
func conMySQL(t *testing.T) (UsersService, *gorm.DB) {
	dsn := os.Getenv("USUARIOS_TEST_DSN")
	if dsn == "" {
		t.Skip("sin USUARIOS_TEST_DSN: este test necesita el MySQL de Usuarios levantado")
	}
	t.Setenv("JWT_SECRET", testSecret)
	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatalf("No se pudo conectar al MySQL de Usuarios: %v", err)
	}
	borrar := func() { db.Where("email LIKE ?", "integracion-%@prueba.local").Delete(&users.UserModel{}) }
	borrar()
	t.Cleanup(borrar)
	return UsersService{Repo: repo.UsersMySQL{DB: db}}, db
}

func sucursal(id uint) *uint { return &id }

// El alta guarda la contraseña con bcrypt y no en texto, y con ella se puede hacer login.
func TestIntegracion_AltaYLogin(t *testing.T) {
	service, db := conMySQL(t)
	nuevo := users.UserModel{Name: "Vendedor de integración", Email: "integracion-vendedor@prueba.local",
		Role: RoleVendedor, BranchID: sucursal(1)}

	creado, err := service.CreateUser(RoleDirector, nil, nuevo, "clave-de-prueba")
	if err != nil {
		t.Fatalf("No se esperaba un error al crear, pero falló: %v", err)
	}

	var fila users.UserModel
	db.First(&fila, creado.ID)
	if !strings.HasPrefix(fila.PasswordHash, "$2a$") || !utils.CheckPassword("clave-de-prueba", fila.PasswordHash) {
		t.Errorf("Se esperaba la contraseña guardada como hash de bcrypt, pero se guardó %q", fila.PasswordHash)
	}

	token, usuario, err := service.Login("integracion-vendedor@prueba.local", "clave-de-prueba")
	if err != nil || token == "" {
		t.Fatalf("Se esperaba poder hacer login, pero se obtuvo el token %q y el error %v", token, err)
	}
	if usuario.ID != creado.ID || usuario.BranchID == nil || *usuario.BranchID != 1 {
		t.Errorf("Se esperaba el usuario %d de la sucursal 1, pero se obtuvo %+v", creado.ID, usuario)
	}
	if _, _, err := service.Login("integracion-vendedor@prueba.local", "otra-clave"); !errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("Se esperaba ErrInvalidCredentials con otra contraseña, pero se obtuvo %v", err)
	}
}

// Cinco altas con el mismo email al mismo tiempo dejan un solo usuario. El service busca el email antes de
// crear, pero dos pedidos pueden buscarlo a la vez y no encontrarlo: lo que lo frena es el índice único de
// la base, y la que llega segunda falla.
func TestIntegracion_EmailRepetidoAlMismoTiempo(t *testing.T) {
	service, db := conMySQL(t)
	const altas = 5
	email := "integracion-repetido@prueba.local"

	var espera sync.WaitGroup
	errores := make(chan error, altas)
	for i := 0; i < altas; i++ {
		espera.Add(1)
		go func() {
			defer espera.Done()
			nuevo := users.UserModel{Name: "Repetido", Email: email, Role: RoleVendedor, BranchID: sucursal(1)}
			_, err := service.CreateUser(RoleDirector, nil, nuevo, "clave-de-prueba")
			errores <- err
		}()
	}
	espera.Wait()
	close(errores)

	creados := 0
	for err := range errores {
		switch {
		case err == nil:
			creados++
		case errors.Is(err, ErrEmailTaken), strings.Contains(err.Error(), "1062"):
			// La rechazó el service o el índice único de MySQL (Error 1062: Duplicate entry).
		default:
			t.Errorf("Error inesperado en un alta repetida: %v", err)
		}
	}
	var filas int64
	db.Model(&users.UserModel{}).Where("email = ?", email).Count(&filas)
	if creados != 1 || filas != 1 {
		t.Errorf("Se esperaba un solo usuario con ese email, pero se crearon %d y hay %d en la base", creados, filas)
	}

	// Una vez creado, el alta siguiente la rechaza el service con su error.
	nuevo := users.UserModel{Name: "Repetido", Email: email, Role: RoleVendedor, BranchID: sucursal(1)}
	if _, err := service.CreateUser(RoleDirector, nil, nuevo, "clave-de-prueba"); !errors.Is(err, ErrEmailTaken) {
		t.Errorf("Se esperaba ErrEmailTaken, pero se obtuvo %v", err)
	}
}

// Pasar un admin de sucursal a director deja la sucursal en NULL en la base, y borrarlo lo saca del todo.
func TestIntegracion_CambiarRolYBorrar(t *testing.T) {
	service, db := conMySQL(t)
	nuevo := users.UserModel{Name: "Admin de integración", Email: "integracion-admin@prueba.local",
		Role: RoleAdminSucursal, BranchID: sucursal(1)}
	creado, err := service.CreateUser(RoleDirector, nil, nuevo, "clave-de-prueba")
	if err != nil {
		t.Fatalf("No se pudo crear el usuario: %v", err)
	}

	if _, err := service.UpdateUser(creado.ID, RoleDirector, nil); err != nil {
		t.Fatalf("No se esperaba un error al cambiar el rol, pero falló: %v", err)
	}
	var fila users.UserModel
	db.First(&fila, creado.ID)
	if fila.Role != RoleDirector || fila.BranchID != nil {
		t.Errorf("Se esperaba DIRECTOR sin sucursal, pero en la base quedó %s con la sucursal %v", fila.Role, fila.BranchID)
	}
	deLaSucursal, _ := service.ListUsers(sucursal(1))
	for _, usuario := range deLaSucursal {
		if usuario.ID == creado.ID {
			t.Error("El usuario ya no es de la sucursal 1, pero sigue apareciendo en su lista")
		}
	}

	if err := service.DeleteUser(directorID, creado.ID); err != nil {
		t.Fatalf("No se esperaba un error al borrar, pero falló: %v", err)
	}
	if _, err := (repo.UsersMySQL{DB: db}).GetUserByID(creado.ID); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Errorf("Se esperaba que el usuario ya no estuviera en la base, pero se obtuvo %v", err)
	}
	if err := service.DeleteUser(directorID, creado.ID); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("Se esperaba ErrUserNotFound al borrarlo de nuevo, pero se obtuvo %v", err)
	}
}
