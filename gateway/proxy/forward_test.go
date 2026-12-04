package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"gateway/logs"
)

// gatewayForward arma el gateway con una sola ruta que reenvía a target. Los logs van a un MySQL que no
// existe: Connect no se conecta al arrancar y lo que no se guarda sale por la consola.
func gatewayForward(t *testing.T, target string) *gin.Engine {
	t.Setenv("MYSQL_DSN", "nadie:nada@tcp(127.0.0.1:1)/logs?timeout=100ms")
	logStore, err := logs.Connect()
	if err != nil {
		t.Fatalf("no se pudo armar el store de logs: %v", err)
	}
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.GET("/api/branches", func(ctx *gin.Context) { ctx.Set("track_id", "track-1") }, NewProxy(logStore).Forward("sucursales", target))
	return router
}

// Si el navegador se va antes de que el servicio responda, no es un error del sistema: 499 y no 503.
func TestForward_BrowserLeavesIsNotAnError(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(time.Second):
		case <-r.Context().Done():
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`[]`))
	}))
	defer slow.Close()
	router := gatewayForward(t, slow.URL)

	requestCtx, cancel := context.WithCancel(context.Background())
	request := httptest.NewRequest(http.MethodGet, "/api/branches", nil).WithContext(requestCtx)
	recorder := httptest.NewRecorder()
	time.AfterFunc(50*time.Millisecond, cancel)
	router.ServeHTTP(recorder, request)

	if recorder.Code != StatusClientClosed {
		t.Fatalf("con el navegador ido esperábamos %d, llegó %d", StatusClientClosed, recorder.Code)
	}
}

// Si el que no responde es el servicio, sigue siendo 503.
func TestForward_ServiceDownIs503(t *testing.T) {
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	target := down.URL
	down.Close()
	router := gatewayForward(t, target)

	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/branches", nil))

	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("con el servicio caído esperábamos 503, llegó %d", recorder.Code)
	}
}
