package main

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
)

// errorAPI es un error que sí se le puede mostrar al usuario.
type errorAPI struct {
	codigo  int
	mensaje string
}

func (e errorAPI) Error() string { return e.mensaje }

func fallo(codigo int, mensaje string) error { return errorAPI{codigo, mensaje} }

func responder(w http.ResponseWriter, codigo int, cuerpo any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(codigo)
	_ = json.NewEncoder(w).Encode(cuerpo)
}

func responderError(w http.ResponseWriter, r *http.Request, err error) {
	var e errorAPI
	if errors.As(err, &e) {
		responder(w, e.codigo, map[string]string{"mensaje": e.mensaje})
		return
	}
	log.Printf("ERROR %s %s: %v", r.Method, r.URL.Path, err)
	responder(w, http.StatusInternalServerError, map[string]string{"mensaje": "Ocurrió un problema en el servidor. Intenta de nuevo."})
}

func leer(w http.ResponseWriter, r *http.Request, destino any) error {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(destino); err != nil && !errors.Is(err, io.EOF) {
		return fallo(http.StatusBadRequest, "La información enviada no es válida.")
	}
	return nil
}

func idRuta(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		return 0, fallo(http.StatusBadRequest, "El identificador no es válido.")
	}
	return id, nil
}

type accion func(http.ResponseWriter, *http.Request) (any, error)

func (s *servidor) publica(f accion) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		datos, err := f(w, r)
		if err != nil {
			responderError(w, r, err)
			return
		}
		responder(w, http.StatusOK, datos)
	}
}

// personal exige la sesión del panel actual y uno de los puestos indicados.
func (s *servidor) personal(f func(http.ResponseWriter, *http.Request, empleado) (any, error), puestos ...int64) http.HandlerFunc {
	return s.publica(func(w http.ResponseWriter, r *http.Request) (any, error) {
		e, err := s.autenticarEmpleado(r)
		if err != nil {
			return nil, err
		}
		for _, p := range puestos {
			if e.Puesto == p {
				return f(w, r, e)
			}
		}
		return nil, fallo(http.StatusForbidden, "Tu puesto no tiene permiso para esta acción.")
	})
}

func (s *servidor) soloTecnico(f func(http.ResponseWriter, *http.Request, tecnico) (any, error)) http.HandlerFunc {
	return s.publica(func(w http.ResponseWriter, r *http.Request) (any, error) {
		t, err := s.autenticarTecnico(r)
		if err != nil {
			return nil, err
		}
		return f(w, r, t)
	})
}

func (s *servidor) rutas() http.Handler {
	const base = "/leovision-soporte"
	m := http.NewServeMux()
	salud := s.publica(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return map[string]string{"estado": "ok"}, s.db.PingContext(r.Context())
	})
	m.HandleFunc("GET "+base+"/salud", salud)
	m.HandleFunc("GET /salud", salud) // Railway revisa aquí: no acepta guiones en la ruta.

	// Administrador, y el dueño sobre toda su empresa
	m.HandleFunc("GET "+base+"/tecnicos", s.personal(s.listarTecnicos, puestoAdministrador, puestoDueno))
	m.HandleFunc("POST "+base+"/tecnicos", s.personal(s.crearTecnico, puestoAdministrador, puestoDueno))
	m.HandleFunc("PUT "+base+"/tecnicos/{id}", s.personal(s.editarTecnico, puestoAdministrador, puestoDueno))
	m.HandleFunc("POST "+base+"/tecnicos/{id}/estado", s.personal(s.estadoTecnico, puestoAdministrador, puestoDueno))
	m.HandleFunc("GET "+base+"/cobradores", s.personal(s.listarCobradores, puestoAdministrador))
	m.HandleFunc("PUT "+base+"/cobradores/{id}", s.personal(s.editarCobrador, puestoAdministrador))
	m.HandleFunc("POST "+base+"/cobradores/{id}/estado", s.personal(s.estadoCobrador, puestoAdministrador))
	m.HandleFunc("GET "+base+"/colonias", s.personal(s.coloniasAdministrador, puestoAdministrador, puestoDueno))
	m.HandleFunc("POST "+base+"/relaciones", s.personal(s.crearRelacion, puestoAdministrador, puestoDueno))
	m.HandleFunc("DELETE "+base+"/relaciones/{id}", s.personal(s.eliminarRelacion, puestoAdministrador, puestoDueno))
	m.HandleFunc("POST "+base+"/reportes/{id}/asignar", s.personal(s.asignarReporte, puestoAdministrador, puestoDueno))

	m.HandleFunc("GET "+base+"/reportes/{id}/cierre", s.personal(s.cierrePersonal, puestoAdministrador, puestoDueno))
	m.HandleFunc("POST "+base+"/reportes/{id}/cerrar", s.personal(s.cerrarPersonal, puestoAdministrador, puestoDueno))
	m.HandleFunc("POST "+base+"/contratos/{id}/cargo", s.personal(s.cambiarInstalacion, puestoAdministrador, puestoDueno))

	// Cargos adicionales: los precios y los ajustes son del administrador y del dueño; solo el dueño aprueba cancelaciones
	m.HandleFunc("GET "+base+"/cargos-instalacion", s.personal(s.listarInstalaciones, puestoAdministrador, puestoDueno))
	m.HandleFunc("POST "+base+"/cargos-instalacion", s.personal(s.crearInstalacion, puestoAdministrador, puestoDueno))
	m.HandleFunc("PUT "+base+"/cargos-instalacion/{id}", s.personal(s.editarInstalacion, puestoAdministrador, puestoDueno))
	m.HandleFunc("POST "+base+"/cargos-instalacion/{id}/estado", s.personal(s.estadoInstalacion, puestoAdministrador, puestoDueno))
	m.HandleFunc("GET "+base+"/precios-servicio", s.personal(s.preciosServicio, puestoAdministrador, puestoDueno))
	m.HandleFunc("PUT "+base+"/precios-servicio/{id}", s.personal(s.guardarPrecio, puestoAdministrador, puestoDueno))
	m.HandleFunc("POST "+base+"/cargos/{id}/ajustar", s.personal(s.ajustarCargo, puestoAdministrador, puestoDueno))
	m.HandleFunc("GET "+base+"/pagos-adicionales/cancelaciones", s.personal(s.cancelacionesPendientes, puestoDueno))
	m.HandleFunc("POST "+base+"/pagos-adicionales/{id}/resolver", s.personal(s.resolverCancelacion, puestoDueno))

	m.HandleFunc("POST "+base+"/reportes/{id}/reagendar", s.personal(s.reagendarPersonal, puestoAdministrador, puestoDueno))
	m.HandleFunc("PUT "+base+"/reportes/{id}/fallos", s.personal(s.cambiarFallos, puestoAdministrador, puestoDueno))
	m.HandleFunc("POST "+base+"/reportes/{id}/pago", s.personal(s.pagarReporte, puestoAdministrador, puestoCobrador, puestoDueno))

	// Dueño: sus administradores, las zonas y el personal de cada uno
	m.HandleFunc("GET "+base+"/administradores", s.personal(s.listarAdministradores, puestoDueno))
	m.HandleFunc("POST "+base+"/administradores", s.personal(s.crearAdministrador, puestoDueno))
	m.HandleFunc("PUT "+base+"/administradores/{id}", s.personal(s.editarAdministrador, puestoDueno))
	m.HandleFunc("POST "+base+"/administradores/{id}/estado", s.personal(s.estadoAdministrador, puestoDueno))
	m.HandleFunc("POST "+base+"/administradores/{id}/permiso-cargos", s.personal(s.permisoCargos, puestoDueno))
	m.HandleFunc("POST "+base+"/administradores/{id}/zonas", s.personal(s.zonasAdministrador, puestoDueno))
	m.HandleFunc("POST "+base+"/administradores/{id}/migrar", s.personal(s.migrarPersonal, puestoDueno))
	m.HandleFunc("DELETE "+base+"/zonas-administrador/{id}", s.personal(s.quitarZona, puestoDueno))
	m.HandleFunc("GET "+base+"/estados-cliente", s.personal(s.estadosCliente, puestoAdministrador, puestoDueno))
	m.HandleFunc("POST "+base+"/estados-cliente", s.personal(s.guardarEstadoCliente, puestoDueno))
	m.HandleFunc("PUT "+base+"/estados-cliente/{id}", s.personal(s.guardarEstadoCliente, puestoDueno))

	// Cobros, historial y corte: cada quien dentro de su alcance
	m.HandleFunc("GET "+base+"/clientes/{id}/finanzas", s.personal(s.finanzasCliente, puestoAdministrador, puestoCobrador, puestoDueno))
	m.HandleFunc("GET "+base+"/clientes/{id}/cargos", s.personal(s.cargosCliente, puestoAdministrador, puestoCobrador, puestoDueno))
	m.HandleFunc("GET "+base+"/clientes/{id}/historial-reportes", s.personal(s.historialReportes, puestoAdministrador, puestoCobrador, puestoDueno))
	m.HandleFunc("GET "+base+"/clientes/{id}/cobro", s.personal(s.datosCobro, puestoAdministrador, puestoCobrador, puestoDueno))
	m.HandleFunc("POST "+base+"/clientes/{id}/pagos-adicionales", s.personal(s.pagarCliente, puestoAdministrador, puestoCobrador, puestoDueno))
	m.HandleFunc("POST "+base+"/contratos/{id}/pagos", s.personal(s.pagarContrato, puestoAdministrador, puestoCobrador, puestoDueno))
	m.HandleFunc("POST "+base+"/pagos-adicionales/{id}/pedir-cancelacion", s.personal(s.pedirCancelacion, puestoAdministrador, puestoCobrador, puestoDueno))
	m.HandleFunc("GET "+base+"/comprobantes/pagos/{id}", s.personal(s.pagoPersonal, puestoAdministrador, puestoCobrador, puestoDueno))
	m.HandleFunc("GET "+base+"/comprobantes/atencion/{id}", s.personal(s.atencionPersonal, puestoAdministrador, puestoCobrador, puestoDueno))
	m.HandleFunc("GET "+base+"/corte-caja/filtros", s.personal(s.filtrosCorte, puestoAdministrador, puestoCobrador, puestoDueno))
	m.HandleFunc("GET "+base+"/corte-caja", s.personal(s.corteCaja, puestoAdministrador, puestoCobrador, puestoDueno))

	// Todo el personal, cada quien dentro de su alcance
	m.HandleFunc("GET "+base+"/mi-cuenta", s.personal(s.miCuenta, puestoAdministrador, puestoCobrador, puestoDueno))
	m.HandleFunc("GET "+base+"/tecnicos-disponibles", s.personal(s.tecnicosDisponibles, puestoAdministrador, puestoCobrador, puestoDueno))
	m.HandleFunc("GET "+base+"/tipos-fallo", s.personal(s.tiposFallo, puestoAdministrador, puestoCobrador, puestoDueno))
	m.HandleFunc("GET "+base+"/clientes/{id}/reportes-abiertos", s.personal(s.reportesAbiertos, puestoAdministrador, puestoCobrador, puestoDueno))
	m.HandleFunc("POST "+base+"/reportes", s.personal(s.crearReporte, puestoAdministrador, puestoCobrador, puestoDueno))
	m.HandleFunc("GET "+base+"/reportes/resumen", s.personal(s.resumenPersonal, puestoAdministrador, puestoCobrador, puestoDueno))
	m.HandleFunc("GET "+base+"/reportes", s.personal(s.reportesPersonal, puestoAdministrador, puestoCobrador, puestoDueno))

	// Consulta para todo el personal, siempre dentro de su empresa
	m.HandleFunc("GET "+base+"/reportes/{id}", s.personal(s.detallePersonal, puestoAdministrador, puestoCobrador, puestoDueno))
	m.HandleFunc("GET "+base+"/clientes/{id}/reportes", s.personal(s.historialCliente, puestoAdministrador, puestoCobrador, puestoDueno))

	// Contratos: todos los levantan y consultan; el administrador y el dueño los asignan, dan de alta o cancelan
	m.HandleFunc("GET "+base+"/contratos/catalogos", s.personal(s.catalogosContrato, puestoAdministrador, puestoCobrador, puestoDueno))
	m.HandleFunc("GET "+base+"/contratos/estadisticas", s.personal(s.estadisticasContratos, puestoAdministrador, puestoDueno))
	m.HandleFunc("GET "+base+"/contratos", s.personal(s.listarContratos, puestoAdministrador, puestoCobrador, puestoDueno))
	m.HandleFunc("POST "+base+"/contratos", s.personal(s.crearContrato, puestoAdministrador, puestoCobrador, puestoDueno))
	m.HandleFunc("POST "+base+"/contratos/{id}/completar", s.personal(s.completarContrato, puestoAdministrador, puestoDueno))
	m.HandleFunc("POST "+base+"/contratos/{id}/cancelar", s.personal(s.cancelarContrato, puestoAdministrador, puestoDueno))
	m.HandleFunc("POST "+base+"/contratos/{id}/asignar", s.personal(s.asignarContrato, puestoAdministrador, puestoDueno))
	m.HandleFunc("GET "+base+"/contratos/{id}", s.personal(s.detalleContratoPersonal, puestoAdministrador, puestoCobrador, puestoDueno))

	// Página pública (sin sesión)
	m.HandleFunc("GET "+base+"/publico/contratar", s.publica(s.datosPublicos))
	m.HandleFunc("POST "+base+"/publico/contratar", s.publica(s.contratarPublico))

	// Técnico
	m.HandleFunc("POST "+base+"/tecnico/iniciar-sesion", s.publica(s.iniciarSesionTecnico))
	m.HandleFunc("GET "+base+"/tecnico/resumen", s.soloTecnico(s.resumenTecnico))
	m.HandleFunc("GET "+base+"/tecnico/reportes", s.soloTecnico(s.reportesTecnico))
	m.HandleFunc("GET "+base+"/tecnico/reportes/{id}", s.soloTecnico(s.detalleTecnico))
	m.HandleFunc("POST "+base+"/tecnico/reportes/{id}/tomar", s.soloTecnico(s.tomarReporte))
	m.HandleFunc("POST "+base+"/tecnico/reportes/{id}/atender", s.soloTecnico(s.atenderReporte))
	m.HandleFunc("POST "+base+"/tecnico/reportes/{id}/reagendar", s.soloTecnico(s.reagendarTecnico))
	m.HandleFunc("POST "+base+"/tecnico/reportes/{id}/cerrar", s.soloTecnico(s.cerrarReporte))
	m.HandleFunc("GET "+base+"/tecnico/reportes/{id}/cierre", s.soloTecnico(s.cierreTecnico))
	m.HandleFunc("GET "+base+"/tecnico/comprobantes/atencion/{id}", s.soloTecnico(s.atencionTecnico))
	m.HandleFunc("GET "+base+"/tecnico/comprobantes/pagos/{id}", s.soloTecnico(s.pagoTecnico))
	m.HandleFunc("GET "+base+"/tecnico/pendientes", s.soloTecnico(s.pendientesTecnico))
	m.HandleFunc("GET "+base+"/tecnico/contratos", s.soloTecnico(s.contratosTecnico))
	m.HandleFunc("GET "+base+"/tecnico/contratos/catalogos", s.soloTecnico(s.catalogosTecnico))
	m.HandleFunc("GET "+base+"/tecnico/contratos/{id}", s.soloTecnico(s.detalleContratoTecnico))
	m.HandleFunc("POST "+base+"/tecnico/contratos/{id}/tomar", s.soloTecnico(s.tomarContrato))
	m.HandleFunc("POST "+base+"/tecnico/contratos/{id}/atender", s.soloTecnico(s.atenderContrato))
	m.HandleFunc("POST "+base+"/tecnico/contratos/{id}/completar", s.soloTecnico(s.completarContratoTecnico))
	return s.cors(m)
}

func (s *servidor) cors(siguiente http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", "Origin")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if o := r.Header.Get("Origin"); s.cfg.origenes[o] {
			w.Header().Set("Access-Control-Allow-Origin", o)
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, data, tecnico-token, ngrok-skip-browser-warning")
			w.Header().Set("Access-Control-Max-Age", "3600")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		siguiente.ServeHTTP(w, r)
	})
}
