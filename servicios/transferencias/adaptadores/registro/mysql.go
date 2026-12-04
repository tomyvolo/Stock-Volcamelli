package registro

import (
	"context"
	"log"
	"os"
	"time"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
)

// MySQL completa el id. created_at lo ponemos al escribir el log y no al guardarlo: como se guardan en
// tandas, si lo pusiera MySQL todos los de una tanda tendrían la misma hora y se desordenaría la traza.
type Log struct {
	CreatedAt time.Time `gorm:"type:timestamp(3);not null;default:CURRENT_TIMESTAMP(3);index:idx_app_logs_created_at"`
	TrackID string `gorm:"size:32;not null;default:'';index:idx_app_logs_track_id"`
	Stage   string `gorm:"size:20;not null;default:'api';index:idx_app_logs_stage"`
	Level   string `gorm:"size:10;not null"`
	Message string `gorm:"type:text;not null"`
}

// Store guarda los logs en segundo plano (ADR-011): Write deja el log en una cola en memoria y vuelve enseguida,
// y una goroutine los inserta en tandas. Así ningún pedido espera a que se guarde su log.
type Store struct {
	db    *gorm.DB
	queue chan Log
}

const (
	// queueSize es cuántos logs pueden esperar en la cola. Si el MySQL de logs está caído tanto tiempo que la
	// cola se llena, los logs nuevos salen solo por la consola.
	queueSize = 10000
	// Los logs se guardan de a batchSize, o cada flushEvery si llegan menos.
	batchSize  = 100
	flushEvery = time.Second
	// saveTimeout es lo máximo que esperamos a que MySQL guarde una tanda.
	saveTimeout = 2 * time.Second
)

func Connect() (*Store, error) {
	dsn := os.Getenv("MYSQL_DSN")
	if dsn == "" {
		dsn = "demo:demo@tcp(localhost:3306)/observabilidad?parseTime=true"
	}
	// Sin probar la conexión: si el MySQL de logs no está o tarda, Transferencias arranca igual y los logs
	// salen por consola hasta que vuelve. Antes se cerraba y quedaba reiniciándose.
	db, err := gorm.Open(mysql.New(mysql.Config{DSN: dsn, SkipInitializeWithVersion: true}), &gorm.Config{DisableAutomaticPing: true})
	if err != nil {
		return nil, err
	}
	go createTable(db)
	return newStore(db, queueSize), nil
}

// newStore arma el Store y arranca la goroutine que guarda los logs.
func newStore(db *gorm.DB, size int) *Store {
	store := &Store{db: db, queue: make(chan Log, size)}
	go store.saveInBackground()
	return store
}

// createTable crea la tabla de logs si no existe, reintentando hasta que el MySQL de logs responda.
func createTable(db *gorm.DB) {
	for {
		err := db.Table("app_logs").AutoMigrate(&Log{})
		if err == nil {
			return
		}
		log.Printf("todavía no se pudo preparar la tabla de logs, se reintenta en %v: %v", retryWait, err)
		time.Sleep(retryWait)
	}
}

// retryWait es cuánto esperamos para volver a intentar crear la tabla de logs.
const retryWait = 10 * time.Second

// Write deja el log en la cola y vuelve enseguida, con el track_id y la etapa cuando corresponda. Si la cola
// está llena, el log completo queda en la consola y el pedido sigue.
func (store *Store) Write(trackID, stage, level, message string) {
	entry := Log{CreatedAt: time.Now(), TrackID: trackID, Stage: stage, Level: level, Message: message}
	select {
	case store.queue <- entry:
	default:
		log.Printf("la cola de logs está llena, el log queda solo en la consola. Log: track_id=%q etapa=%s nivel=%s %s",
			trackID, stage, level, message)
	}
}

// saveInBackground junta los logs de la cola y los guarda de a batchSize, o cada flushEvery si llegan menos.
func (store *Store) saveInBackground() {
	ticker := time.NewTicker(flushEvery)
	defer ticker.Stop()
	batch := make([]Log, 0, batchSize)
	for {
		select {
		case entry := <-store.queue:
			batch = append(batch, entry)
			if len(batch) < batchSize {
				continue
			}
		case <-ticker.C:
			if len(batch) == 0 {
				continue
			}
		}
		store.save(batch)
		batch = batch[:0]
	}
}

// save inserta una tanda en la tabla que lee Grafana. Si MySQL no la guarda a tiempo, cada log de la tanda
// queda completo en la consola.
func (store *Store) save(batch []Log) {
	ctx, cancel := context.WithTimeout(context.Background(), saveTimeout)
	defer cancel()
	err := store.db.WithContext(ctx).Table("app_logs").Create(&batch).Error
	if err != nil {
		for _, l := range batch {
			log.Printf("no se pudo guardar el log en MySQL: %v. Log: track_id=%q etapa=%s nivel=%s %s",
				err, l.TrackID, l.Stage, l.Level, l.Message)
		}
	}
}

// Escribir es lo que usa el centro (puertos.Registro): todo lo de Transferencias va con la etapa "transferencias".
func (store *Store) Escribir(trackID, nivel, mensaje string) {
	store.Write(trackID, "transferencias", nivel, mensaje)
}
