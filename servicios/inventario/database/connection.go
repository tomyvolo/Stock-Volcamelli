package database

import (
	"log"
	"os"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
)

// ConnectDB devuelve la conexión de GORM al MySQL de Inventario.
// En Docker, DB_DSN apunta al servicio mysql-inventario.
func ConnectDB() *gorm.DB {
	dsn := os.Getenv("DB_DSN")
	if dsn == "" {
		dsn = "inventario:inventario_local@tcp(localhost:3306)/inventario?parseTime=true"
	}
	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{})
	if err != nil {
		log.Fatalf("no se pudo conectar al MySQL de Inventario: %v", err)
	}
	// Las dos instancias comparten la base, que acepta 151 conexiones. Sin tope, con 200 pedidos a la vez
	// entre las dos las pasaban y MySQL respondía "Too many connections". Con 50 cada una quedan 100: los
	// pedidos de más esperan una conexión libre en lugar de fallar.
	sqlDB, err := db.DB()
	if err != nil {
		log.Fatalf("no se pudo configurar la conexión al MySQL de Inventario: %v", err)
	}
	sqlDB.SetMaxOpenConns(50)
	sqlDB.SetMaxIdleConns(50)
	log.Println("Conectado a MySQL!")
	return db
}
