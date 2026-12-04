package logs

import (
	"bytes"
	"log"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
)

// hungStore arma un Store contra un servidor que acepta la conexión y nunca responde,
// como un MySQL de logs saturado.
func hungStore(t *testing.T) *Store {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("No se pudo abrir el puerto: %v", err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { conn.Close() })
		}
	}()

	dsn := "demo:demo@tcp(" + listener.Addr().String() + ")/logs?parseTime=true"
	db, err := gorm.Open(mysql.New(mysql.Config{DSN: dsn, SkipInitializeWithVersion: true}), &gorm.Config{DisableAutomaticPing: true})
	if err != nil {
		t.Fatalf("No se pudo armar GORM: %v", err)
	}
	return newStore(db, queueSize)
}

// consola junta lo que se escribe con log desde varias goroutines.
type consola struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (c *consola) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.Write(p)
}

func (c *consola) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

func capturarConsola(t *testing.T) *consola {
	c := &consola{}
	log.SetOutput(c)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return c
}

// Write no espera a MySQL: deja el log en la cola y vuelve enseguida. Si MySQL no responde, al vencer el tiempo
// de guardado el log queda completo en la consola.
func TestWrite_DoesNotBlockWhenMySQLHangs(t *testing.T) {
	store := hungStore(t)
	console := capturarConsola(t)

	start := time.Now()
	store.Write("track-1", "gateway", "error", "mensaje que no se tiene que perder")
	elapsed := time.Since(start)

	if elapsed > 50*time.Millisecond {
		t.Errorf("Se esperaba que Write volviera enseguida, pero tardó %v", elapsed)
	}
	// Se guarda en la próxima tanda (hasta flushEvery) y MySQL tiene saveTimeout para responder.
	limite := time.Now().Add(flushEvery + saveTimeout + 2*time.Second)
	for time.Now().Before(limite) && !strings.Contains(console.String(), "mensaje que no se tiene que perder") {
		time.Sleep(50 * time.Millisecond)
	}
	for _, want := range []string{"track-1", "gateway", "error", "mensaje que no se tiene que perder"} {
		if !strings.Contains(console.String(), want) {
			t.Errorf("En la consola tenía que estar %q, pero quedó: %s", want, console.String())
		}
	}
}

// Si la cola está llena, el log no se pierde: queda en la consola y Write tampoco espera.
func TestWrite_QueueFull(t *testing.T) {
	// Una cola sin lugar y sin goroutine que la vacíe: cualquier log la encuentra llena.
	store := &Store{queue: make(chan Log)}
	console := capturarConsola(t)

	store.Write("track-2", "gateway", "warn", "log con la cola llena")

	for _, want := range []string{"cola de logs está llena", "track-2", "log con la cola llena"} {
		if !strings.Contains(console.String(), want) {
			t.Errorf("En la consola tenía que estar %q, pero quedó: %s", want, console.String())
		}
	}
}

// Write pone la hora del log al escribirlo, no al guardarlo, así los logs de una tanda conservan su orden.
func TestWrite_TakesTheTimeWhenWritten(t *testing.T) {
	store := &Store{queue: make(chan Log, 1)}
	before := time.Now()

	store.Write("track-3", "gateway", "info", "con hora")

	entry := <-store.queue
	if entry.CreatedAt.Before(before) || entry.CreatedAt.After(time.Now()) {
		t.Errorf("Se esperaba la hora del momento de escribir, pero se obtuvo %v", entry.CreatedAt)
	}
}
