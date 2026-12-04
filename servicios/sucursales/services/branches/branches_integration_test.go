package branches

// Tests de integración contra el MySQL de Sucursales. Los unitarios usan un mock en memoria, que no prueba
// lo que hace la base: cómo guarda las tildes ni qué hace GORM al modificar una sucursal que no existe.
//
// Necesitan el sistema levantado y la variable SUCURSALES_TEST_DSN (el comando está en docs/TESTS.md). Sin
// ella se saltean. Crean sucursales con el nombre "Integración ..." y las borran al terminar.

import (
	"errors"
	"os"
	"testing"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"sucursales/models/branches"
	repo "sucursales/repositories/branches"
)

// conMySQL arma el service contra el MySQL real, sin la caché, para probar lo que queda guardado en la base.
func conMySQL(t *testing.T) (BranchesService, *gorm.DB) {
	dsn := os.Getenv("SUCURSALES_TEST_DSN")
	if dsn == "" {
		t.Skip("sin SUCURSALES_TEST_DSN: este test necesita el MySQL de Sucursales levantado")
	}
	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatalf("No se pudo conectar al MySQL de Sucursales: %v", err)
	}
	borrar := func() { db.Where("name LIKE ?", "Integración %").Delete(&branches.BranchModel{}) }
	borrar()
	t.Cleanup(borrar)
	return BranchesService{Repo: repo.BranchesMySQL{DB: db}}, db
}

// Una sucursal nueva queda guardada sin los espacios de más y con las tildes bien, y al modificarla cambia
// la misma fila.
func TestIntegracion_AltaYModificacion(t *testing.T) {
	service, _ := conMySQL(t)

	creada, err := service.CreateBranch("  Integración Río Cuarto  ", " Av. Sabattini 2100, Río Cuarto ")
	if err != nil {
		t.Fatalf("No se esperaba un error al crear, pero falló: %v", err)
	}
	if creada.ID == 0 {
		t.Fatal("Se esperaba que MySQL le asignara un id")
	}

	leida, err := service.GetBranch(creada.ID)
	if err != nil {
		t.Fatalf("No se pudo leer la sucursal recién creada: %v", err)
	}
	if leida.Name != "Integración Río Cuarto" || leida.Address != "Av. Sabattini 2100, Río Cuarto" {
		t.Errorf("Se esperaba la sucursal sin espacios de más y con las tildes bien, pero se leyó %+v", leida)
	}

	if _, err := service.UpdateBranch(creada.ID, "Integración Río Cuarto", "Bv. Roca 500, Río Cuarto"); err != nil {
		t.Fatalf("No se esperaba un error al modificar, pero falló: %v", err)
	}
	leida, _ = service.GetBranch(creada.ID)
	if leida.Address != "Bv. Roca 500, Río Cuarto" {
		t.Errorf("Se esperaba la dirección nueva, pero se leyó %q", leida.Address)
	}

	lista, err := service.GetBranches()
	if err != nil {
		t.Fatalf("No se pudo listar: %v", err)
	}
	veces := 0
	for _, sucursal := range lista {
		if sucursal.ID == creada.ID {
			veces++
		}
	}
	if veces != 1 {
		t.Errorf("Se esperaba la sucursal una sola vez en la lista, pero apareció %d veces", veces)
	}
}

// Modificar una sucursal que no existe responde "no existe" y no la crea. Save de GORM, si no encuentra la
// fila, la inserta: lo que lo evita es que el service la busca antes de modificarla.
func TestIntegracion_ModificarUnaQueNoExiste(t *testing.T) {
	service, db := conMySQL(t)

	var ultima uint
	db.Model(&branches.BranchModel{}).Select("COALESCE(MAX(id), 0)").Scan(&ultima)
	id := ultima + 1000

	_, err := service.UpdateBranch(id, "Integración Fantasma", "Calle Falsa 123")
	if !errors.Is(err, ErrBranchNotFound) {
		t.Fatalf("Se esperaba ErrBranchNotFound, pero se obtuvo %v", err)
	}
	var filas int64
	db.Model(&branches.BranchModel{}).Where("id = ?", id).Count(&filas)
	if filas != 0 {
		t.Errorf("Modificar una sucursal que no existe no tendría que crearla, pero quedó en la base")
	}
	if _, err := service.GetBranch(id); !errors.Is(err, ErrBranchNotFound) {
		t.Errorf("Se esperaba ErrBranchNotFound al leerla, pero se obtuvo %v", err)
	}
}
