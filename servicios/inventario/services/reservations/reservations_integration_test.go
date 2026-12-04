package reservations

// Tests de integración: corren el servicio de reservas contra el MySQL de Inventario de verdad, con sus
// bloqueos de fila, su CHECK y sus transacciones. Los mocks no prueban nada de eso.
//
// Necesitan Docker levantado. Se corren desde servicios/inventario con:
//
//	INVENTARIO_TEST_DSN="inventario:<clave del .env>@tcp(127.0.0.1:3308)/inventario?parseTime=true" go test ./services/reservations/ -run Integracion -v
//
// Sin INVENTARIO_TEST_DSN se saltean, así go test ./... sigue andando sin Docker.
//
// Cada test crea su propio producto, con stock en las sucursales 900 y 901, que no existen en Sucursales:
// no toca los datos de prueba. Al terminar borra todo lo que creó.

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"inventario/models/products"
	"inventario/models/reservations"
	"inventario/models/stock"
	productsRepo "inventario/repositories/products"
	stockRepo "inventario/repositories/stock"
)

const (
	origenDePrueba  = 900
	destinoDePrueba = 901
)

// conMySQL arma el servicio contra el MySQL real y crea un producto con total unidades en el origen.
func conMySQL(t *testing.T, total int) (ReservationsService, *gorm.DB, uint) {
	dsn := os.Getenv("INVENTARIO_TEST_DSN")
	if dsn == "" {
		t.Skip("sin INVENTARIO_TEST_DSN: este test necesita el MySQL de Inventario levantado")
	}
	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatalf("No se pudo conectar al MySQL de Inventario: %v", err)
	}

	producto := products.ProductModel{Name: "Producto del test de integración", Description: "Lo crea y lo borra el test de integración de reservas"}
	if err := db.Create(&producto).Error; err != nil {
		t.Fatalf("No se pudo crear el producto de prueba: %v", err)
	}
	t.Cleanup(func() {
		db.Where("product_id = ?", producto.ID).Delete(&reservations.ReservationModel{})
		db.Where("product_id = ?", producto.ID).Delete(&stock.StockRow{})
		db.Delete(&products.ProductModel{}, producto.ID)
	})
	if err := db.Create(&stock.StockRow{ProductID: producto.ID, BranchID: origenDePrueba, Total: total}).Error; err != nil {
		t.Fatalf("No se pudo cargar el stock de prueba: %v", err)
	}

	service := ReservationsService{
		Repo:         stockRepo.StockChangesMySQL{DB: db},
		ProductsRepo: productsRepo.ProductsMySQL{DB: db},
	}
	return service, db, producto.ID
}

func reservaDePrueba(transferID string, productID uint, cantidad int) reservations.ReservationModel {
	return reservations.ReservationModel{TransferID: transferID, ProductID: productID,
		OriginBranchID: origenDePrueba, DestinationBranchID: destinoDePrueba, Quantity: cantidad}
}

// leerStock devuelve la fila de stock del producto en el origen, tal como quedó en MySQL.
func leerStock(t *testing.T, db *gorm.DB, productID uint) stock.StockRow {
	var fila stock.StockRow
	if err := db.Where("product_id = ? AND branch_id = ?", productID, origenDePrueba).Take(&fila).Error; err != nil {
		t.Fatalf("No se pudo leer el stock: %v", err)
	}
	return fila
}

func contarReservas(t *testing.T, db *gorm.DB, productID uint) int64 {
	var cantidad int64
	if err := db.Model(&reservations.ReservationModel{}).
		Where("product_id = ? AND status = ?", productID, reservations.StatusActive).
		Count(&cantidad).Error; err != nil {
		t.Fatalf("No se pudieron contar las reservas: %v", err)
	}
	return cantidad
}

// Hay 10 unidades y llegan 20 transferencias al mismo tiempo, cada una por 1 unidad. Tienen que reservarse
// exactamente 10: ni una más (no se vende lo que no hay), ni una menos (no se pierde ninguna por un deadlock).
func TestIntegracion_ReservasAlMismoTiempo(t *testing.T) {
	service, db, productID := conMySQL(t, 10)

	const pedidos = 20
	errores := make([]error, pedidos)
	var wg sync.WaitGroup
	for i := 0; i < pedidos; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errores[i] = service.Reserve(reservaDePrueba(fmt.Sprintf("integracion-%d-%d", productID, i), productID, 1))
		}(i)
	}
	wg.Wait()

	reservadas := 0
	for i, err := range errores {
		switch {
		case err == nil:
			reservadas++
		case !errors.Is(err, ErrInsufficientStock):
			t.Errorf("La transferencia %d falló por algo que no es falta de stock: %v", i, err)
		}
	}
	if reservadas != 10 {
		t.Errorf("Se esperaba que se reservaran 10 transferencias, pero se reservaron %d", reservadas)
	}
	if fila := leerStock(t, db, productID); fila.Reserved != 10 || fila.Total != 10 {
		t.Errorf("Se esperaba total 10 y reservado 10, pero quedó total %d y reservado %d", fila.Total, fila.Reserved)
	}
	if cantidad := contarReservas(t, db, productID); cantidad != 10 {
		t.Errorf("Se esperaban 10 reservas ACTIVA en MySQL, pero hay %d", cantidad)
	}
}

// Transferencias manda la misma reserva dos veces al mismo tiempo (por ejemplo, el pedido y su reintento).
// Las dos tienen que responder bien, y las unidades se reservan una sola vez.
func TestIntegracion_MismaReservaDosVeces(t *testing.T) {
	service, db, productID := conMySQL(t, 10)
	transferID := fmt.Sprintf("integracion-%d-repetida", productID)

	errores := make([]error, 2)
	var wg sync.WaitGroup
	for i := range errores {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errores[i] = service.Reserve(reservaDePrueba(transferID, productID, 3))
		}(i)
	}
	wg.Wait()

	for i, err := range errores {
		if err != nil {
			t.Errorf("El pedido %d tenía que responder bien, pero falló: %v", i, err)
		}
	}
	if fila := leerStock(t, db, productID); fila.Reserved != 3 {
		t.Errorf("Se esperaba que se reservaran 3 unidades una sola vez, pero quedaron %d reservadas", fila.Reserved)
	}
	if cantidad := contarReservas(t, db, productID); cantidad != 1 {
		t.Errorf("Se esperaba 1 reserva en MySQL, pero hay %d", cantidad)
	}
}

// Después de liberar, las unidades vuelven al disponible y la misma transferencia ya no se puede reservar.
func TestIntegracion_LiberarDevuelveLasUnidades(t *testing.T) {
	service, db, productID := conMySQL(t, 10)
	transferID := fmt.Sprintf("integracion-%d-liberada", productID)

	if _, err := service.Reserve(reservaDePrueba(transferID, productID, 4)); err != nil {
		t.Fatalf("No se pudo reservar: %v", err)
	}
	if _, err := service.Release(transferID); err != nil {
		t.Fatalf("No se pudo liberar: %v", err)
	}
	if fila := leerStock(t, db, productID); fila.Reserved != 0 || fila.Total != 10 {
		t.Errorf("Se esperaba total 10 y reservado 0, pero quedó total %d y reservado %d", fila.Total, fila.Reserved)
	}
	if _, err := service.Reserve(reservaDePrueba(transferID, productID, 4)); !errors.Is(err, ErrReservationReleased) {
		t.Errorf("Se esperaba ErrReservationReleased al reservar de nuevo, pero se obtuvo %v", err)
	}
}
