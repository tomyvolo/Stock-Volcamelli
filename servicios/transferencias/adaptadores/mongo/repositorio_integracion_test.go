package mongo

// Tests de integración del repositorio contra el MongoDB de Transferencias. Los tests de aplicacion usan un
// repositorio en memoria, que no prueba lo que hace MongoDB: cómo se guarda y se lee cada campo del documento,
// los filtros y el orden de las consultas, y qué transferencias toman los procesos de fondo.
//
// Necesitan el sistema levantado y la variable TRANSFERENCIAS_TEST_MONGO_URI (el comando está en
// docs/TESTS.md). Sin ella se saltean. Usan una base aparte, transferencias_test, que borran al terminar: en
// la base del sistema, los procesos de fondo tomarían las transferencias de prueba y las mandarían a Rumbo.

import (
	"context"
	"errors"
	"os"
	"reflect"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/bson"

	"transferencias/dominio"
	"transferencias/puertos"
)

const baseDePrueba = "transferencias_test"

func conMongo(t *testing.T) *Repositorio {
	uri := os.Getenv("TRANSFERENCIAS_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("sin TRANSFERENCIAS_TEST_MONGO_URI: este test necesita el MongoDB de Transferencias levantado")
	}
	repo, err := Conectar(uri, baseDePrueba)
	if err != nil {
		t.Fatalf("No se pudo conectar al MongoDB de Transferencias: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	repo.transferencias.DeleteMany(ctx, bson.M{})
	repo.procesos.DeleteMany(ctx, bson.M{})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		repo.transferencias.Database().Drop(ctx)
	})
	return repo
}

// MongoDB guarda las fechas en UTC y con milisegundos, así que las de los tests ya van así.
var ahora = time.Now().UTC().Truncate(time.Millisecond)

func transferencia(id string, origen, destino uint, estado dominio.Estado, creada time.Time) *dominio.Transferencia {
	return &dominio.Transferencia{
		ID: id, ProductoID: 1, NombreProducto: "Harina 000", Cantidad: 2, OrigenID: origen, DestinoID: destino,
		Origen:    dominio.Ubicacion{Nombre: "Origen", Direccion: "Dirección del origen"},
		Destino:   dominio.Ubicacion{Nombre: "Destino", Direccion: "Dirección del destino"},
		CreadaPor: 1, CreadaEn: creada, Estado: estado,
		Historial: []dominio.CambioDeEstado{{Estado: estado, Fecha: creada, Detalle: "creada en el test"}},
	}
}

func ids(lista []*dominio.Transferencia) []string {
	resultado := []string{}
	for _, t := range lista {
		resultado = append(resultado, t.ID)
	}
	return resultado
}

// Una transferencia con todos sus campos vuelve igual de MongoDB, y guardarla de nuevo reemplaza el mismo
// documento: el estado y su historial cambian juntos.
func TestIntegracion_GuardarYObtener(t *testing.T) {
	repo := conMongo(t)
	hora := ahora.Add(48 * time.Hour)
	actualizada := ahora.Add(time.Minute)
	motivo := "El cliente ya no lo necesita"
	original := &dominio.Transferencia{
		ID: "trf-integracion", ProductoID: 1, NombreProducto: "Harina 000", Cantidad: 4, OrigenID: 1, DestinoID: 2,
		Origen:    dominio.Ubicacion{Nombre: "Córdoba Centro", Direccion: "Av. Colón 1250, Córdoba"},
		Destino:   dominio.Ubicacion{Nombre: "Nueva Córdoba", Direccion: "Bv. San Juan 480, Córdoba"},
		CreadaPor: 3, CreadaEn: ahora, TrackID: "track-integracion",
		HoraLlegadaPedida: &hora, Observaciones: "Portón de carga",
		Estado: dominio.Programada,
		Historial: []dominio.CambioDeEstado{
			{Estado: dominio.Reservada, Fecha: ahora, Detalle: "Stock reservado"},
			{Estado: dominio.Programada, Fecha: ahora.Add(time.Second), Detalle: "Rumbo reservó la franja"},
		},
		IDRumbo: "sol-integracion", Franja: &dominio.Franja{Inicio: hora, Fin: hora.Add(2 * time.Hour)},
		DemoraMinutos: 15, ActualizadoEnRumbo: &actualizada, CancelacionPorEnviar: &motivo, EventosPorPublicar: true,
	}

	if err := repo.Guardar(original); err != nil {
		t.Fatalf("No se pudo guardar: %v", err)
	}
	leida, err := repo.Obtener("trf-integracion")
	if err != nil {
		t.Fatalf("No se pudo leer: %v", err)
	}
	if !reflect.DeepEqual(leida, original) {
		t.Errorf("La transferencia no volvió igual de MongoDB.\nGuardada: %+v\nLeída:    %+v", original, leida)
	}

	original.Estado = dominio.Cancelada
	original.Historial = append(original.Historial, dominio.CambioDeEstado{Estado: dominio.Cancelada, Fecha: ahora.Add(2 * time.Second), Detalle: motivo})
	if err := repo.Guardar(original); err != nil {
		t.Fatalf("No se pudo guardar el cambio: %v", err)
	}
	leida, _ = repo.Obtener("trf-integracion")
	if leida.Estado != dominio.Cancelada || len(leida.Historial) != 3 {
		t.Errorf("Se esperaba CANCELADA con 3 cambios en el historial, pero se leyó %s con %d", leida.Estado, len(leida.Historial))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if cantidad, _ := repo.transferencias.CountDocuments(ctx, bson.M{"_id": "trf-integracion"}); cantidad != 1 {
		t.Errorf("Guardar de nuevo tenía que reemplazar el documento, pero hay %d", cantidad)
	}

	if _, err := repo.Obtener("no-existe"); !errors.Is(err, puertos.ErrNoExiste) {
		t.Errorf("Se esperaba ErrNoExiste para una transferencia que no existe, pero se obtuvo %v", err)
	}
}

// La lista filtra por sucursal (de origen o de destino) y por estado, trae las más nuevas primero y pagina.
func TestIntegracion_ListarFiltraYOrdena(t *testing.T) {
	repo := conMongo(t)
	for _, t2 := range []*dominio.Transferencia{
		transferencia("a", 1, 2, dominio.Reservada, ahora),
		transferencia("b", 2, 3, dominio.Programada, ahora.Add(1*time.Minute)),
		transferencia("c", 3, 1, dominio.Cancelada, ahora.Add(2*time.Minute)),
		transferencia("d", 2, 3, dominio.Reservada, ahora.Add(3*time.Minute)),
	} {
		if err := repo.Guardar(t2); err != nil {
			t.Fatalf("No se pudo guardar %s: %v", t2.ID, err)
		}
	}

	casos := []struct {
		nombre string
		filtro puertos.Filtro
		ids    []string
		total  int64
	}{
		{"las de la sucursal 1, que salen o llegan", puertos.Filtro{SucursalID: 1, Pagina: 1, Tamanio: 20}, []string{"c", "a"}, 2},
		{"las reservadas", puertos.Filtro{Estado: dominio.Reservada, Pagina: 1, Tamanio: 20}, []string{"d", "a"}, 2},
		{"las reservadas de la sucursal 3", puertos.Filtro{SucursalID: 3, Estado: dominio.Reservada, Pagina: 1, Tamanio: 20}, []string{"d"}, 1},
		{"la segunda página de a 2", puertos.Filtro{Pagina: 2, Tamanio: 2}, []string{"b", "a"}, 4},
	}
	for _, caso := range casos {
		t.Run(caso.nombre, func(t *testing.T) {
			lista, total, err := repo.Listar(caso.filtro)
			if err != nil {
				t.Fatalf("No se pudo listar: %v", err)
			}
			if !reflect.DeepEqual(ids(lista), caso.ids) || total != caso.total {
				t.Errorf("Se esperaban %v con total %d, pero se obtuvieron %v con total %d", caso.ids, caso.total, ids(lista), total)
			}
		})
	}
}

// Los procesos de fondo toman solo las que tienen algo por mandar, de la más vieja a la más nueva.
func TestIntegracion_PendientesDeEnvio(t *testing.T) {
	repo := conMongo(t)
	motivo := "Ya no hace falta"

	sinRumbo := transferencia("sin-rumbo", 1, 2, dominio.Reservada, ahora.Add(2*time.Minute))
	conCancelacion := transferencia("con-cancelacion", 1, 2, dominio.Programada, ahora)
	conCancelacion.IDRumbo, conCancelacion.CancelacionPorEnviar = "sol-1", &motivo
	conLiberacion := transferencia("con-liberacion", 1, 2, dominio.Cancelada, ahora.Add(1*time.Minute))
	conLiberacion.LiberacionPorEnviar = true
	conEventos := transferencia("con-eventos", 1, 2, dominio.Completada, ahora.Add(3*time.Minute))
	conEventos.IDRumbo, conEventos.EventosPorPublicar = "sol-2", true
	yaEnRumbo := transferencia("ya-en-rumbo", 1, 2, dominio.Programada, ahora.Add(4*time.Minute))
	yaEnRumbo.IDRumbo = "sol-3"
	terminada := transferencia("terminada", 1, 2, dominio.Completada, ahora.Add(5*time.Minute))
	terminada.IDRumbo = "sol-4"

	for _, t2 := range []*dominio.Transferencia{sinRumbo, conCancelacion, conLiberacion, conEventos, yaEnRumbo, terminada} {
		if err := repo.Guardar(t2); err != nil {
			t.Fatalf("No se pudo guardar %s: %v", t2.ID, err)
		}
	}

	pendientes, err := repo.PendientesDeEnvio()
	if err != nil {
		t.Fatalf("No se pudieron buscar las pendientes: %v", err)
	}
	esperadas := []string{"con-cancelacion", "con-liberacion", "sin-rumbo", "con-eventos"}
	if !reflect.DeepEqual(ids(pendientes), esperadas) {
		t.Errorf("Se esperaban %v, pero se obtuvieron %v", esperadas, ids(pendientes))
	}
}

// Hasta dónde leímos los cambios de Rumbo empieza en cero y después devuelve lo último guardado.
func TestIntegracion_UltimaConsulta(t *testing.T) {
	repo := conMongo(t)

	desde, err := repo.UltimaConsulta()
	if err != nil || !desde.IsZero() {
		t.Fatalf("Sin consultas previas se esperaba la fecha cero, pero se obtuvo %v y el error %v", desde, err)
	}
	if err := repo.GuardarUltimaConsulta(ahora); err != nil {
		t.Fatalf("No se pudo guardar: %v", err)
	}
	if err := repo.GuardarUltimaConsulta(ahora.Add(time.Minute)); err != nil {
		t.Fatalf("No se pudo guardar: %v", err)
	}
	desde, _ = repo.UltimaConsulta()
	if !desde.Equal(ahora.Add(time.Minute)) {
		t.Errorf("Se esperaba %v, pero se obtuvo %v", ahora.Add(time.Minute), desde)
	}
}
