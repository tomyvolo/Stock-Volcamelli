import { vi } from "vitest";
import { openEvents, parseEvents } from "../events";

// Cambia si la pestaña está en segundo plano y avisa como lo hace el navegador.
function setHidden(hidden) {
  Object.defineProperty(document, "hidden", { configurable: true, get: () => hidden });
  document.dispatchEvent(new Event("visibilitychange"));
}

// Un fetch a /api/events que deja la conexión abierta hasta que la cierran.
function openStreamFetch() {
  return vi.fn((url, { signal }) =>
    Promise.resolve({
      ok: true,
      status: 200,
      body: {
        getReader: () => ({
          read: () => new Promise((resolve, reject) => signal.addEventListener("abort", () => reject(new Error("cerrada")))),
        }),
      },
    })
  );
}

describe("openEvents", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    setHidden(false);
  });

  // El navegador abre como mucho 6 conexiones a un mismo servidor: una pestaña que no se ve no ocupa una.
  it("cierra la conexión cuando la pestaña pasa a segundo plano y la abre al volver", async () => {
    const fetchMock = openStreamFetch();
    vi.stubGlobal("fetch", fetchMock);
    const status = [];

    const close = openEvents(() => {}, (ok) => status.push(ok));
    await vi.waitFor(() => expect(status).toEqual([true]));

    setHidden(true);
    await vi.waitFor(() => expect(status).toEqual([true, false]));
    expect(fetchMock.mock.calls[0][1].signal.aborted).toBe(true);

    setHidden(false);
    await vi.waitFor(() => expect(status).toEqual([true, false, true]));
    expect(fetchMock).toHaveBeenCalledTimes(2);
    close();
  });

  it("no se conecta si la pestaña se abrió en segundo plano", async () => {
    setHidden(true);
    const fetchMock = openStreamFetch();
    vi.stubGlobal("fetch", fetchMock);

    const close = openEvents(() => {}, () => {});
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(fetchMock).not.toHaveBeenCalled();

    setHidden(false);
    await vi.waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(1));
    close();
  });
});

describe("parseEvents", () => {
  it("separa los mensajes de Server-Sent Events", () => {
    const text =
      'event: StockActualizado\ndata: {"sucursalId":1,"productoId":4,"disponible":6}\n\n' +
      'event: TransferenciaActualizada\ndata: {"transferenciaId":"abc","estado":"PROGRAMADA"}\n\n';

    const { events, rest } = parseEvents(text);

    expect(events).toEqual([
      { type: "StockActualizado", data: { sucursalId: 1, productoId: 4, disponible: 6 } },
      { type: "TransferenciaActualizada", data: { transferenciaId: "abc", estado: "PROGRAMADA" } },
    ]);
    expect(rest).toBe("");
  });

  // Lo que llega cortado por la red se completa con lo próximo que llegue.
  it("guarda el mensaje a medias para la próxima lectura", () => {
    const first = parseEvents('event: StockActualizado\ndata: {"sucursalId":1');
    expect(first.events).toEqual([]);

    const second = parseEvents(first.rest + ',"productoId":4}\n\n');
    expect(second.events).toEqual([{ type: "StockActualizado", data: { sucursalId: 1, productoId: 4 } }]);
  });

  // Tiempo Real manda ":" cada 25 segundos para que la conexión no se corte.
  it("ignora los avisos de conexión viva", () => {
    const { events } = parseEvents(":\n\n:\n\n");

    expect(events).toEqual([]);
  });
});
