package observability

import (
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var httpRequests = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "requests_total",
	Help: "Cantidad de respuestas HTTP.",
}, []string{"route", "status"})

var requestDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
	Name: "request_duration_seconds",
	Help: "Duración de las respuestas HTTP en segundos.",
	// Los rangos que trae Prometheus empiezan en 5 ms, y estas consultas tardan alrededor de 1 ms:
	// sumamos rangos chicos para poder calcular el p95 con y sin caché.
	Buckets: []float64{0.0002, 0.0004, 0.0006, 0.0008, 0.001, 0.0015, 0.002, 0.003, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10},
}, []string{"route", "status"})

// Con estos tres contadores Grafana calcula el porcentaje de aciertos de la caché.
var (
	CacheHits = promauto.NewCounter(prometheus.CounterOpts{
		Name: "cache_hits_total",
		Help: "Consultas que se respondieron desde Memcached.",
	})
	CacheMisses = promauto.NewCounter(prometheus.CounterOpts{
		Name: "cache_misses_total",
		Help: "Consultas que no estaban en Memcached y fueron a MySQL.",
	})
	CacheErrors = promauto.NewCounter(prometheus.CounterOpts{
		Name: "cache_errors_total",
		Help: "Veces que Memcached no respondió al leer o al guardar.",
	})
)

// RecordMetrics mide una vez cada petición atendida por un controller.
func RecordMetrics(ctx *gin.Context) {
	startTime := time.Now()
	ctx.Next()

	route := ctx.FullPath()
	statusCode := strconv.Itoa(ctx.Writer.Status())

	httpRequests.WithLabelValues(route, statusCode).Inc()
	requestDuration.WithLabelValues(route, statusCode).Observe(time.Since(startTime).Seconds())
}
