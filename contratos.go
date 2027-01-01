package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Un contrato es la solicitud de instalación de alguien que todavía no es cliente.
// Vive en solicitud_contrato y pasa a la tabla usuario hasta que se completa la instalación.

type planPublico struct {
	ID          int64  `json:"id"`
	Nombre      string `json:"nombre"`
	Bajada      int    `json:"velocidadBajada"`
	Subida      int    `json:"velocidadSubida"`
	Precio      int    `json:"precio"`
	Promocional *int   `json:"precioPromocional"`
	Instalacion int    `json:"instalacion"`
	TV          bool   `json:"tv"`
}

type paquete struct {
	ID     int64  `json:"id"`
	Nombre string `json:"nombre"`
	Precio int    `json:"precio"`
}

type contrato struct {
	ID          int64      `json:"id"`
	Nombre      string     `json:"nombre"`
	Apellidos   string     `json:"apellidos"`
	Telefono    string     `json:"telefono"`
	Colonia     colonia    `json:"colonia"`
	Direccion   *string    `json:"direccion"`
	Referencia  string     `json:"referencia"`
	Comentarios *string    `json:"comentarios"`
	Plan        *string    `json:"plan"`
	Precio      *int       `json:"precio"`
	IDPaquete   *int64     `json:"idPaquete"`
	Estado      string     `json:"estado"`
	IDTecnico   *int64     `json:"idTecnico"`
	Tecnico     *string    `json:"tecnico"`
	LevantadoP  *string    `json:"levantadoPor"` // null: lo pidió el propio cliente
	AtendidoPor *string    `json:"atendidoPor"`
	Motivo      *string    `json:"motivo"`
	IDUsuario   *int64     `json:"idUsuario"`
	Creado      time.Time  `json:"creado"`
	Asignado    *time.Time `json:"asignado"`
	Tomado      *time.Time `json:"tomado"`
	Atendiendo  *time.Time `json:"atendiendo"`
	Cerrado     *time.Time `json:"cerrado"`
	Historial   []evento   `json:"historial,omitempty"`

	// Costo de la instalación, aparte de la mensualidad. Estado vacío: todavía no se define.
	Cobro struct {
		Estado string `json:"estado"`
		Total  dinero `json:"total"`
		Saldo  dinero `json:"saldo"`
		Fijo   bool   `json:"fijo"` // El técnico no lo puede cambiar por otro.
	} `json:"cobro"`
	Cargo *cargo `json:"cargo,omitempty"` // Con desglose y pagos, solo en el detalle.
}

// Cada pestaña de instalaciones agrupa uno o más estados.
var (
	gruposContrato = map[string]string{
		"pendientes": "'PENDIENTE'", "asignados": "'ASIGNADO'", "proceso": "'TOMADO','ATENDIENDO'",
		"instalados": "'COMPLETADO'", "cancelados": "'CANCELADO'",
	}
	gruposContratoTecnico = map[string]string{
		"pendientes": "'ASIGNADO'", "tomados": "'TOMADO'", "atendiendo": "'ATENDIENDO'", "instalados": "'COMPLETADO'",
	}
)

const contratoAbierto = "k.estado NOT IN ('COMPLETADO','CANCELADO')"

const tablasContrato = ` FROM solicitud_contrato k JOIN colonia c ON c.id = k.coloniafk
	LEFT JOIN cliente p ON p.id = k.levantado_por LEFT JOIN cliente a ON a.id = k.atendido_por
	LEFT JOIN tecnico t ON t.id_tecnico = k.tecnicofk LEFT JOIN tecnico ta ON ta.id_tecnico = k.alta_tecnicofk
	LEFT JOIN cargo g ON g.solicitudfk = k.id_solicitud`

const consultaContrato = `SELECT k.id_solicitud, k.nombre, k.apellidos, k.telefono, c.id, c.comentario, k.direccion,
	k.referencia, k.comentarios, k.plan_nombre, k.plan_precio, k.paquete_internetfk, k.estado, k.tecnicofk, CONCAT(t.nombre, ' ', t.apellidos),
	CONCAT(p.nombre, ' ', p.apellidos), COALESCE(CONCAT(ta.nombre, ' ', ta.apellidos), CONCAT(a.nombre, ' ', a.apellidos)),
	k.motivo_cancelacion, k.usuariofk, k.fecha_creacion, k.fecha_asignacion, k.fecha_tomado, k.fecha_atendiendo, k.fecha_cierre,
	COALESCE(g.estado, ''), COALESCE(g.total, 0), COALESCE(g.saldo, 0),
	COALESCE((SELECT MAX(i.fijo) FROM cargo_detalle d JOIN cargo_instalacion i ON i.id_cargo_instalacion = d.cargo_instalacionfk WHERE d.cargofk = g.id_cargo), 1)` + tablasContrato

func leerContrato(f interface{ Scan(...any) error }) (contrato, error) {
	var k contrato
	err := f.Scan(&k.ID, &k.Nombre, &k.Apellidos, &k.Telefono, &k.Colonia.ID, &k.Colonia.Nombre, &k.Direccion, &k.Referencia, &k.Comentarios,
		&k.Plan, &k.Precio, &k.IDPaquete, &k.Estado, &k.IDTecnico, &k.Tecnico, &k.LevantadoP, &k.AtendidoPor, &k.Motivo, &k.IDUsuario,
		&k.Creado, &k.Asignado, &k.Tomado, &k.Atendiendo, &k.Cerrado, &k.Cobro.Estado, &k.Cobro.Total, &k.Cobro.Saldo, &k.Cobro.Fijo)
	return k, err
}

// alcanceContrato: administrador y dueño ven los de su empresa; el cobrador, solo los que levantó.
func alcanceContrato(e empleado) alcance {
	if e.Puesto == puestoCobrador {
		return alcance{"k.fk_idempresa = ? AND k.levantado_por = ?", []any{e.Empresa, e.ID}}
	}
	return alcance{"k.fk_idempresa = ?", []any{e.Empresa}}
}

func alcanceContratoTecnico(t tecnico) alcance {
	return alcance{"k.fk_idempresa = ? AND k.tecnicofk = ?", []any{t.Empresa, t.ID}}
}

func anotarContrato(ctx context.Context, tx *sql.Tx, id int64, estado, actor string, idTecnico any, fecha time.Time) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO solicitud_historial (solicitudfk, estado, actor, tecnicofk, fecha) VALUES (?, ?, ?, ?, ?)`,
		id, estado, actor, idTecnico, fecha)
	return err
}

// ubicarEmpresaPublica decide a qué empresa pertenecen los contratos que llegan de la página.
func (s *servidor) ubicarEmpresaPublica() {
	if s.cfg.empresaPublica > 0 {
		return
	}
	var n int
	var id int64
	for _, filtro := range []string{"nombre_empresa LIKE '%leovision%'", "TRUE"} {
		if err := s.db.QueryRow(`SELECT COUNT(*), COALESCE(MIN(id_empresa), 0) FROM empresa WHERE `+filtro).Scan(&n, &id); err != nil {
			break
		}
		if n == 1 {
			s.cfg.empresaPublica = id
			return
		}
	}
	log.Print("AVISO: define EMPRESA_PUBLICA con el id_empresa de la página web para recibir contratos desde ahí")
}

func (s *servidor) planes(ctx context.Context) ([]planPublico, error) {
	filas, err := s.db.QueryContext(ctx, `SELECT id_plan, nombre, velocidad_bajada, velocidad_subida, precio, precio_promocional, instalacion, tv
		FROM plan_publico WHERE activo = 1 ORDER BY orden, id_plan`)
	if err != nil {
		return nil, err
	}
	defer filas.Close()
	lista := []planPublico{}
	for filas.Next() {
		var p planPublico
		if err := filas.Scan(&p.ID, &p.Nombre, &p.Bajada, &p.Subida, &p.Precio, &p.Promocional, &p.Instalacion, &p.TV); err != nil {
			return nil, err
		}
		lista = append(lista, p)
	}
	return lista, filas.Err()
}

func (s *servidor) opciones(ctx context.Context, consulta string, args ...any) ([]colonia, error) {
	filas, err := s.db.QueryContext(ctx, consulta, args...)
	if err != nil {
		return nil, err
	}
	defer filas.Close()
	lista := []colonia{}
	for filas.Next() {
		var c colonia
		if err := filas.Scan(&c.ID, &c.Nombre); err != nil {
			return nil, err
		}
		lista = append(lista, c)
	}
	return lista, filas.Err()
}

// coloniasEmpresa trae todas las colonias, no solo las del empleado: cualquiera puede levantar en cualquier zona.
func (s *servidor) coloniasEmpresa(ctx context.Context, empresa int64) ([]colonia, error) {
	return s.opciones(ctx, `SELECT id, comentario FROM colonia WHERE fk_idempresa = ? ORDER BY comentario, id`, empresa)
}

// ---- Página pública ----

func (s *servidor) datosPublicos(_ http.ResponseWriter, r *http.Request) (any, error) {
	planes, err := s.planes(r.Context())
	if err != nil {
		return nil, err
	}
	colonias, err := s.coloniasEmpresa(r.Context(), s.cfg.empresaPublica)
	return map[string]any{"planes": planes, "colonias": colonias}, err
}

type datosContrato struct {
	Nombre, Apellidos, Telefono, Direccion, Referencia, Comentarios string
	IdTecnico, IdColonia, IdPaquete, IdPlan                         int64
	Clave                                                           string // Repetir la petición con la misma clave no crea otro contrato.
	Instalacion                                                     costoInstalacion
	Sitio                                                           string // Campo trampa: una persona nunca lo ve ni lo llena.
}

// costoInstalacion llega al levantar el contrato o al dar de alta. Sin concepto, queda por definir.
type costoInstalacion struct {
	IdConcepto      int64
	Descuento       dinero
	MotivoDescuento string
	Pago            *cobro
}

// aplicar registra el costo y, si lo hay, el pago. Regresa el pago para imprimir su comprobante.
func (c costoInstalacion) aplicar(ctx context.Context, tx *sql.Tx, a actor, idContrato int64, ahora time.Time) (int64, error) {
	if c.IdConcepto > 0 {
		if _, err := ponerInstalacion(ctx, tx, a, idContrato, c.IdConcepto, descuento{c.Descuento, c.MotivoDescuento}, ahora); err != nil {
			return 0, err
		}
	}
	if c.Pago == nil || c.Pago.Monto == 0 {
		return 0, nil
	}
	return cobrar(ctx, tx, a, *c.Pago, instalacion, 0, ahora, `g.solicitudfk = ?`, idContrato)
}

func largo(t string) int { return utf8.RuneCountInString(t) }

func (d *datosContrato) validar() error {
	for _, c := range []*string{&d.Nombre, &d.Apellidos, &d.Direccion, &d.Referencia, &d.Comentarios} {
		*c = strings.TrimSpace(*c)
	}
	d.Nombre, d.Apellidos = capitalizar(d.Nombre), capitalizar(d.Apellidos)
	d.Telefono = normalizarTelefono(d.Telefono)
	switch {
	case largo(d.Nombre) < 2 || largo(d.Nombre) > 100:
		return fallo(http.StatusBadRequest, "Escribe el nombre.")
	case largo(d.Apellidos) < 2 || largo(d.Apellidos) > 150:
		return fallo(http.StatusBadRequest, "Escribe los apellidos.")
	case d.Telefono == "":
		return fallo(http.StatusBadRequest, "El teléfono debe tener 10 dígitos.")
	case d.IdColonia <= 0:
		return fallo(http.StatusBadRequest, "Elige la colonia.")
	case largo(d.Referencia) < 3 || largo(d.Referencia) > 255:
		return fallo(http.StatusBadRequest, "Escribe una referencia para ubicar el domicilio (máximo 255 letras).")
	case largo(d.Direccion) > 255:
		return fallo(http.StatusBadRequest, "La dirección no puede pasar de 255 letras.")
	case largo(d.Comentarios) > 500:
		return fallo(http.StatusBadRequest, "Los comentarios no pueden pasar de 500 letras.")
	}
	return nil
}

// capitalizar escribe los nombres igual que leovisionTV-API: primera letra de cada palabra en mayúscula.
func capitalizar(t string) string {
	inicio := true
	return strings.Map(func(c rune) rune {
		if unicode.IsSpace(c) {
			inicio = true
			return ' '
		}
		if inicio {
			inicio = false
			return unicode.ToUpper(c)
		}
		return unicode.ToLower(c)
	}, strings.TrimSpace(t))
}

func (s *servidor) contratarPublico(w http.ResponseWriter, r *http.Request) (any, error) {
	if s.cfg.empresaPublica == 0 {
		return nil, fallo(http.StatusServiceUnavailable, "Por ahora no podemos recibir tu solicitud aquí.")
	}
	var d datosContrato
	if err := leer(w, r, &d); err != nil {
		return nil, err
	}
	if d.Sitio != "" {
		return nil, fallo(http.StatusBadRequest, "La información enviada no es válida.")
	}
	if err := d.validar(); err != nil {
		return nil, err
	}
	llave := "contrato|" + ipCliente(r)
	if !s.intento.permitido(llave, 5) {
		return nil, fallo(http.StatusTooManyRequests, "Ya recibimos varias solicitudes desde tu conexión. Intenta de nuevo en 10 minutos.")
	}
	var repetidas int
	if err := s.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM solicitud_contrato
		WHERE telefono = ? AND estado NOT IN ('COMPLETADO','CANCELADO') AND fk_idempresa = ?`, d.Telefono, s.cfg.empresaPublica).Scan(&repetidas); err != nil {
		return nil, err
	}
	if repetidas > 0 {
		return nil, fallo(http.StatusConflict, "Ya tenemos una solicitud con ese teléfono. Te llamaremos para agendar la instalación.")
	}
	d.Clave, d.Instalacion = "", costoInstalacion{} // El costo lo define el personal.
	id, _, err := s.guardarContrato(r.Context(), d, s.cfg.empresaPublica, nil)
	if err != nil {
		return nil, err
	}
	s.intento.registrarFallo(llave) // Cuenta los envíos de esta conexión, no solo los errores.
	return map[string]int64{"id": id}, nil
}

// guardarContrato confirma que la colonia y el plan existan y sean de la empresa.
// Sin empleado (nil), lo pidió el cliente desde la página.
func (s *servidor) guardarContrato(ctx context.Context, d datosContrato, empresa int64, e *empleado) (int64, int64, error) {
	var levanto any
	actor := "El cliente, desde la página"
	if e != nil {
		levanto, actor = e.ID, e.Nombre
		if d.IdTecnico != 0 && !e.Asigna {
			return 0, 0, errPermiso
		}
	}
	var nombre sql.NullString
	var precio sql.NullInt64
	var idPlan, idPaquete any
	var err error
	if e == nil {
		idPlan = d.IdPlan
		err = s.db.QueryRowContext(ctx, `SELECT nombre, COALESCE(precio_promocional, precio) FROM plan_publico WHERE id_plan = ? AND activo = 1`,
			d.IdPlan).Scan(&nombre, &precio)
	} else if d.IdPaquete > 0 {
		idPaquete = d.IdPaquete
		err = s.db.QueryRowContext(ctx, `SELECT descripcion, precio FROM paquete_internet WHERE id = ? AND fk_idempresa = ?`,
			d.IdPaquete, empresa).Scan(&nombre, &precio)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, fallo(http.StatusBadRequest, "Ese plan ya no está disponible. Elige otro.")
	}
	if err != nil {
		return 0, 0, err
	}
	var id, idPago int64
	ahora := s.ahora()
	err = s.transaccion(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `INSERT INTO solicitud_contrato
			(nombre, apellidos, telefono, coloniafk, direccion, referencia, comentarios, plan_publicofk, paquete_internetfk,
			 plan_nombre, plan_precio, levantado_por, clave, fk_idempresa, fecha_creacion)
		SELECT ?, ?, ?, c.id, ?, ?, ?, ?, ?, ?, ?, ?, ?, c.fk_idempresa, ? FROM colonia c WHERE c.id = ? AND c.fk_idempresa = ?`,
			d.Nombre, d.Apellidos, d.Telefono, textoOpcional(d.Direccion), d.Referencia, textoOpcional(d.Comentarios), idPlan, idPaquete,
			nombre, precio, levanto, textoOpcional(d.Clave), ahora, d.IdColonia, empresa)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fallo(http.StatusBadRequest, "Elige una colonia de la lista.")
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		if err := anotarContrato(ctx, tx, id, "PENDIENTE", actor, nil, ahora); err != nil || e == nil {
			return err
		}
		if idPago, err = d.Instalacion.aplicar(ctx, tx, e.actor(), id, ahora); err != nil || d.IdTecnico == 0 {
			return err
		}
		return entregarContrato(ctx, tx, *e, id, d.IdTecnico, ahora)
	})
	if duplicado(err) && e != nil && d.Clave != "" { // La misma petición llegó dos veces: se responde con el contrato que ya existe.
		err = s.db.QueryRowContext(ctx, `SELECT k.id_solicitud, COALESCE((SELECT MIN(p.id_pago) FROM pago_adicional p WHERE p.solicitudfk = k.id_solicitud), 0)
			FROM solicitud_contrato k WHERE k.clave = ? AND k.fk_idempresa = ? AND k.levantado_por = ?`, d.Clave, empresa, e.ID).Scan(&id, &idPago)
		if errors.Is(err, sql.ErrNoRows) {
			err = fallo(http.StatusConflict, "Esa operación ya se usó. Cierra la ventana y vuelve a intentar.")
		}
	}
	return id, idPago, err
}

// ---- Panel ----

func (s *servidor) catalogosContrato(_ http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	return s.catalogos(r, e.actor())
}

func (s *servidor) catalogosTecnico(_ http.ResponseWriter, r *http.Request, t tecnico) (any, error) {
	return s.catalogos(r, t.actor())
}

func (s *servidor) catalogos(r *http.Request, a actor) (any, error) {
	empresa := a.Empresa
	colonias, err := s.coloniasEmpresa(r.Context(), empresa)
	if err != nil {
		return nil, err
	}
	modems, err := s.opciones(r.Context(), `SELECT id_onu, modelo FROM onu_model WHERE fk_idempresa = ? ORDER BY modelo`, empresa)
	if err != nil {
		return nil, err
	}
	filas, err := s.db.QueryContext(r.Context(), `SELECT id, descripcion, precio FROM paquete_internet WHERE fk_idempresa = ? ORDER BY precio, descripcion`, empresa)
	if err != nil {
		return nil, err
	}
	defer filas.Close()
	paquetes := []paquete{}
	for filas.Next() {
		var p paquete
		if err := filas.Scan(&p.ID, &p.Nombre, &p.Precio); err != nil {
			return nil, err
		}
		paquetes = append(paquetes, p)
	}
	if err := filas.Err(); err != nil {
		return nil, err
	}
	instalaciones, err := s.conceptosInstalacion(r.Context(), empresa, true)
	if err != nil {
		return nil, err
	}
	metodos, err := s.metodosPago(r.Context())
	return map[string]any{"colonias": colonias, "paquetes": paquetes, "modems": modems, "instalaciones": instalaciones, "metodos": metodos, "cobra": a.Cobra, "autoriza": a.Autoriza}, err
}

func (s *servidor) crearContrato(w http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	var d datosContrato
	if err := leer(w, r, &d); err != nil {
		return nil, err
	}
	if err := d.validar(); err != nil {
		return nil, err
	}
	if len(d.Clave) > 40 {
		return nil, fallo(http.StatusBadRequest, "La información enviada no es válida.")
	}
	id, idPago, err := s.guardarContrato(r.Context(), d, e.Empresa, &e)
	return map[string]int64{"id": id, "idPago": idPago}, err
}

func (s *servidor) listarContratos(_ http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	return s.listaContratos(r, alcanceContrato(e), gruposContrato)
}

func (s *servidor) contratosTecnico(_ http.ResponseWriter, r *http.Request, t tecnico) (any, error) {
	return s.listaContratos(r, alcanceContratoTecnico(t), gruposContratoTecnico)
}

func (s *servidor) listaContratos(r *http.Request, a alcance, grupos map[string]string) (any, error) {
	q := r.URL.Query()
	estados, ok := grupos[q.Get("grupo")]
	if !ok {
		return nil, fallo(http.StatusBadRequest, "El grupo de contratos no es válido.")
	}
	// Lo abierto se muestra completo; lo cerrado, por rango de fechas (este mes si no se indica).
	desde, fin, err := s.rango(r)
	if err != nil {
		return nil, err
	}
	base := " WHERE " + a.donde + " AND (" + contratoAbierto + " OR (k.fecha_cierre >= ? AND k.fecha_cierre < ?))"
	args := append(append([]any{}, a.args...), desde, fin)
	totales := map[string]int{}
	for g := range grupos {
		totales[g] = 0
	}
	cuenta, err := s.db.QueryContext(r.Context(), "SELECT k.estado, COUNT(*) FROM solicitud_contrato k"+base+" GROUP BY k.estado", args...)
	if err != nil {
		return nil, err
	}
	defer cuenta.Close()
	for cuenta.Next() {
		var estado string
		var n int
		if err := cuenta.Scan(&estado, &n); err != nil {
			return nil, err
		}
		for g, lista := range grupos {
			if strings.Contains(lista, "'"+estado+"'") {
				totales[g] += n
			}
		}
	}
	if err := cuenta.Err(); err != nil {
		return nil, err
	}

	donde := base + " AND k.estado IN (" + estados + ")"
	if b := strings.TrimSpace(q.Get("buscar")); b != "" {
		patron := "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(b) + "%"
		numero, _ := strconv.ParseInt(strings.TrimLeft(b, "#0"), 10, 64)
		donde += " AND (k.id_solicitud = ? OR CONCAT(k.nombre, ' ', k.apellidos) LIKE ? OR k.telefono LIKE ? OR c.comentario LIKE ? OR CONCAT(t.nombre, ' ', t.apellidos) LIKE ?)"
		args = append(args, numero, patron, patron, patron, patron)
	}
	var total int
	if err := s.db.QueryRowContext(r.Context(), "SELECT COUNT(*)"+tablasContrato+donde, args...).Scan(&total); err != nil {
		return nil, err
	}
	orden := " ORDER BY k.fecha_creacion, k.id_solicitud"
	if g := q.Get("grupo"); g == "instalados" || g == "cancelados" {
		orden = " ORDER BY k.fecha_cierre DESC, k.id_solicitud DESC"
	}
	pagina, _ := strconv.Atoi(q.Get("pagina"))
	filas, err := s.db.QueryContext(r.Context(), consultaContrato+donde+orden+" LIMIT ? OFFSET ?", append(args, porPagina, max(pagina, 0)*porPagina)...)
	if err != nil {
		return nil, err
	}
	defer filas.Close()
	lista := []contrato{}
	for filas.Next() {
		k, err := leerContrato(filas)
		if err != nil {
			return nil, err
		}
		lista = append(lista, k)
	}
	return map[string]any{"total": total, "totales": totales, "contratos": lista}, filas.Err()
}

func (s *servidor) detalleContratoPersonal(_ http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	return s.detalleContrato(r, alcanceContrato(e))
}

func (s *servidor) detalleContratoTecnico(_ http.ResponseWriter, r *http.Request, t tecnico) (any, error) {
	return s.detalleContrato(r, alcanceContratoTecnico(t))
}

func (s *servidor) detalleContrato(r *http.Request, a alcance) (any, error) {
	id, err := idRuta(r)
	if err != nil {
		return nil, err
	}
	k, err := leerContrato(s.db.QueryRowContext(r.Context(), consultaContrato+" WHERE k.id_solicitud = ? AND "+a.donde, append([]any{id}, a.args...)...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errSinContrato
	}
	if err != nil {
		return nil, err
	}
	filas, err := s.db.QueryContext(r.Context(), `SELECT h.estado, h.actor, CONCAT(t.nombre, ' ', t.apellidos), h.fecha
		FROM solicitud_historial h LEFT JOIN tecnico t ON t.id_tecnico = h.tecnicofk WHERE h.solicitudfk = ? ORDER BY h.id`, id)
	if err != nil {
		return nil, err
	}
	defer filas.Close()
	for filas.Next() {
		var ev evento
		if err := filas.Scan(&ev.Estado, &ev.Actor, &ev.Tecnico, &ev.Fecha); err != nil {
			return nil, err
		}
		k.Historial = append(k.Historial, ev)
	}
	if err := filas.Err(); err != nil {
		return nil, err
	}
	k.Cargo, err = s.buscarCargo(r.Context(), `WHERE g.solicitudfk = ?`, id)
	return k, err
}

var errSinContrato = fallo(http.StatusNotFound, "No encontramos ese contrato.")

// bloquear aparta el contrato para que dos personas no lo cambien a la vez. Regresa su estado y técnico actual.
func bloquear(ctx context.Context, tx *sql.Tx, id int64, a alcance) (string, sql.NullInt64, error) {
	var estado string
	var idTecnico sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT k.estado, k.tecnicofk FROM solicitud_contrato k WHERE k.id_solicitud = ? AND `+a.donde+` FOR UPDATE`,
		append([]any{id}, a.args...)...).Scan(&estado, &idTecnico)
	if errors.Is(err, sql.ErrNoRows) {
		return "", idTecnico, errSinContrato
	}
	if err == nil && (estado == "COMPLETADO" || estado == "CANCELADO") {
		err = fallo(http.StatusConflict, "Ese contrato ya se cerró. Actualiza la lista.")
	}
	return estado, idTecnico, err
}

// asignarContrato entrega la instalación a un técnico del administrador. No exige que atienda esa colonia:
// una instalación puede tocarle a quien esté disponible.
func (s *servidor) asignarContrato(w http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	id, err := idRuta(r)
	if err != nil {
		return nil, err
	}
	var d struct{ IdTecnico int64 }
	if err := leer(w, r, &d); err != nil {
		return nil, err
	}
	ahora := s.ahora()
	return s.ok(s.transaccion(r.Context(), func(tx *sql.Tx) error {
		_, actual, err := bloquear(r.Context(), tx, id, alcanceContrato(e))
		if err != nil {
			return err
		}
		if actual.Valid && actual.Int64 == d.IdTecnico {
			return fallo(http.StatusConflict, "Ese técnico ya tiene asignada esta instalación.")
		}
		return entregarContrato(r.Context(), tx, e, id, d.IdTecnico, ahora)
	}))
}

// entregarContrato pone la instalación en manos del técnico, al levantarla o después.
func entregarContrato(ctx context.Context, tx *sql.Tx, e empleado, id, idTecnico int64, ahora time.Time) error {
	if apto, err := tecnicoApto(ctx, tx, e, idTecnico, 0); err != nil {
		return err
	} else if !apto {
		return fallo(http.StatusBadRequest, "Elige un técnico activo de tu equipo.")
	}
	// Al cambiar de técnico, el nuevo empieza desde el principio.
	if _, err := tx.ExecContext(ctx, `UPDATE solicitud_contrato SET estado = 'ASIGNADO', tecnicofk = ?, asignado_por = ?,
		fecha_asignacion = ?, fecha_tomado = NULL, fecha_atendiendo = NULL WHERE id_solicitud = ?`, idTecnico, e.ID, ahora, id); err != nil {
		return err
	}
	return anotarContrato(ctx, tx, id, "ASIGNADO", e.Nombre, idTecnico, ahora)
}

func (s *servidor) tomarContrato(_ http.ResponseWriter, r *http.Request, t tecnico) (any, error) {
	return s.avanzarContrato(r, t, "ASIGNADO", "TOMADO", "fecha_tomado")
}

func (s *servidor) atenderContrato(_ http.ResponseWriter, r *http.Request, t tecnico) (any, error) {
	return s.avanzarContrato(r, t, "TOMADO", "ATENDIENDO", "fecha_atendiendo")
}

func (s *servidor) avanzarContrato(r *http.Request, t tecnico, desde, hasta, columna string) (any, error) {
	id, err := idRuta(r)
	if err != nil {
		return nil, err
	}
	ahora := s.ahora()
	return s.ok(s.transaccion(r.Context(), func(tx *sql.Tx) error {
		res, err := tx.ExecContext(r.Context(), fmt.Sprintf(`UPDATE solicitud_contrato SET estado = ?, %s = ?
			WHERE id_solicitud = ? AND tecnicofk = ? AND estado = ?`, columna), hasta, ahora, id, t.ID, desde)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return errCambio
		}
		return anotarContrato(r.Context(), tx, id, hasta, t.Nombre, t.ID, ahora)
	}))
}

var errCambio = fallo(http.StatusConflict, "Esta instalación cambió de estado o ya no está asignada a ti. Actualiza la lista.")

func (s *servidor) fecha(t, campo string) (time.Time, error) {
	f, err := time.ParseInLocation("2006-01-02", t, s.zona)
	if err != nil || f.Year() < 2000 || f.Year() > 2100 {
		return f, fallo(http.StatusBadRequest, "Revisa la "+campo+".")
	}
	return f, nil
}

func (s *servidor) completarContrato(w http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	return s.darDeAlta(w, r, alcanceContrato(e), e.actor())
}

func (s *servidor) completarContratoTecnico(w http.ResponseWriter, r *http.Request, t tecnico) (any, error) {
	return s.darDeAlta(w, r, alcanceContratoTecnico(t), t.actor())
}

// darDeAlta crea el cliente con los datos ya validados. Escribe las mismas columnas que "crear-usuario" de leovisionTV-API.
// El administrador puede hacerlo en cualquier momento; el técnico, cuando ya está instalando.
func (s *servidor) darDeAlta(w http.ResponseWriter, r *http.Request, a alcance, quien actor) (any, error) {
	empresa, idEmpleado, idTecnico := quien.Empresa, quien.Empleado, quien.Tecnico
	id, err := idRuta(r)
	if err != nil {
		return nil, err
	}
	var d struct {
		datosContrato
		FechaAlta, FechaPago, Serie, Enlace string
		IdModem                             int64
		Adeudo                              float64
		Mensualidad                         struct{ IdMetodo int64 } // Con método: también pagó su primer mes.
	}
	if err := leer(w, r, &d); err != nil {
		return nil, err
	}
	if err := d.validar(); err != nil {
		return nil, err
	}
	alta, err := s.fecha(d.FechaAlta, "fecha de alta")
	if err != nil {
		return nil, err
	}
	pago, err := s.fecha(d.FechaPago, "fecha de corte")
	if err != nil {
		return nil, err
	}
	d.Serie, d.Enlace = strings.ToUpper(strings.TrimSpace(d.Serie)), strings.TrimSpace(d.Enlace)
	switch {
	case d.IdPaquete <= 0:
		return nil, fallo(http.StatusBadRequest, "Elige el plan que se instaló.")
	case d.Mensualidad.IdMetodo > 0 && quien.Empleado == nil:
		return nil, fallo(http.StatusForbidden, "La mensualidad la cobra un administrador o cobrador.")
	case d.Adeudo < 0 || d.Adeudo > 1_000_000:
		return nil, fallo(http.StatusBadRequest, "El saldo inicial no es válido.")
	case largo(d.Serie) > 100 || largo(d.Enlace) > 255:
		return nil, fallo(http.StatusBadRequest, "La serie o el enlace son demasiado largos.")
	case d.Enlace != "" && !strings.HasPrefix(d.Enlace, "https://"):
		return nil, fallo(http.StatusBadRequest, "El enlace debe empezar con https://")
	}
	var idUsuario, idPago int64
	ahora := s.ahora()
	err = s.transaccion(r.Context(), func(tx *sql.Tx) error {
		ctx := r.Context()
		estado, _, err := bloquear(ctx, tx, id, a)
		if err != nil {
			return err
		}
		if idTecnico != nil && estado != "ATENDIENDO" {
			return errCambio
		}
		var estadoCliente sql.NullInt64
		var plan sql.NullString
		var precio sql.NullInt64
		var modemOK, coloniaOK bool
		columna := "fk_estado_activo"
		if d.Adeudo > 0 {
			columna = "fk_estado_adeudo"
		}
		if err := tx.QueryRowContext(ctx, `SELECT (SELECT `+columna+` FROM empresa WHERE id_empresa = ?),
				(SELECT descripcion FROM paquete_internet WHERE id = ? AND fk_idempresa = ?), (SELECT precio FROM paquete_internet WHERE id = ?),
				? = 0 OR EXISTS(SELECT 1 FROM onu_model WHERE id_onu = ? AND fk_idempresa = ?), EXISTS(SELECT 1 FROM colonia WHERE id = ? AND fk_idempresa = ?)`,
			empresa, d.IdPaquete, empresa, d.IdPaquete, d.IdModem, d.IdModem, empresa, d.IdColonia, empresa).
			Scan(&estadoCliente, &plan, &precio, &modemOK, &coloniaOK); err != nil {
			return err
		}
		switch {
		case !plan.Valid || !modemOK || !coloniaOK:
			return fallo(http.StatusBadRequest, "Revisa la colonia, el plan y el módem elegidos.")
		case !estadoCliente.Valid:
			return fallo(http.StatusConflict, "Tu empresa no tiene configurados los estados de cliente (activo y adeudo).")
		}
		var modem any
		if d.IdModem > 0 {
			modem = d.IdModem
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO internet_servicio (activo, fecha_pago, modelo_onufk, paquete_internetfk, sn) VALUES (1, ?, ?, ?, ?)`,
			pago, modem, d.IdPaquete, textoOpcional(d.Serie))
		if duplicado(err) {
			return fallo(http.StatusConflict, "Esa serie de módem ya está asignada a otro cliente.")
		}
		if err != nil {
			return err
		}
		idServicio, err := res.LastInsertId()
		if err != nil {
			return err
		}
		res, err = tx.ExecContext(ctx, `INSERT INTO usuario (adeudo, fecha_inscripcion, coloniafk, estado_usuariofk, fk_idempresa, internet_servicio,
				apellido, direccion, nombre, numero_telefono, referencia, url) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			d.Adeudo, alta, d.IdColonia, estadoCliente.Int64, empresa, idServicio,
			d.Apellidos, textoOpcional(d.Direccion), d.Nombre, d.Telefono, d.Referencia, textoOpcional(d.Enlace))
		if err != nil {
			return err
		}
		if idUsuario, err = res.LastInsertId(); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE solicitud_contrato SET estado = 'COMPLETADO', usuariofk = ?, atendido_por = ?, alta_tecnicofk = ?, fecha_cierre = ?,
				nombre = ?, apellidos = ?, telefono = ?, coloniafk = ?, direccion = ?, referencia = ?, paquete_internetfk = ?, plan_nombre = ?, plan_precio = ?
			WHERE id_solicitud = ?`, idUsuario, idEmpleado, idTecnico, ahora, d.Nombre, d.Apellidos, d.Telefono, d.IdColonia, textoOpcional(d.Direccion),
			d.Referencia, d.IdPaquete, plan, precio, id)
		if err != nil {
			return err
		}
		// El costo de instalación y lo que ya haya pagado pasan al cliente recién creado.
		if _, err := tx.ExecContext(ctx, `UPDATE cargo SET usuariofk = ? WHERE solicitudfk = ?`, idUsuario, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE pago_adicional SET usuariofk = ? WHERE solicitudfk = ?`, idUsuario, id); err != nil {
			return err
		}
		if idPago, err = d.Instalacion.aplicar(ctx, tx, quien, id, ahora); err != nil {
			return err
		}
		if d.Mensualidad.IdMetodo > 0 {
			if err := primerMes(ctx, tx, quien, idUsuario, d.IdPaquete, precio.Int64, d.Mensualidad.IdMetodo, d.Adeudo, ahora); err != nil {
				return err
			}
		}
		return anotarContrato(ctx, tx, id, "COMPLETADO", quien.Nombre, idTecnico, ahora)
	})
	return map[string]int64{"idUsuario": idUsuario, "idPago": idPago}, err
}

// primerMes registra la mensualidad pagada al contratar, igual que "pagar-servicio" de leovisionTV-API:
// va a "pagos" e "historial", nunca junto con la instalación. Si no debía nada, queda como saldo a favor.
func primerMes(ctx context.Context, tx *sql.Tx, a actor, idUsuario, idPaquete, precio, idMetodo int64, adeudo float64, ahora time.Time) error {
	if precio <= 0 {
		return fallo(http.StatusBadRequest, "El plan elegido no tiene precio mensual.")
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO pagos (cancelacion_proceso, fk_metodo, monto, saldo_anterior, servicio_contratado_fk, fk_cliente, hora, concepto, fecha_pago)
		SELECT 0, id_metodo_pago, ?, ?, ?, ?, ?, ?, ? FROM metodo_pago WHERE id_metodo_pago = ?`,
		precio, adeudo, idPaquete, a.Empleado, ahora.Format("15:04:05"), "Primera mensualidad - "+ahora.Format("02/01/2006"), ahora.Format("2006-01-02"), idMetodo)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fallo(http.StatusBadRequest, "Elige el método de pago de la mensualidad.")
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO historial (fk_pago, fk_usuario) VALUES (?, ?)`, id, idUsuario); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE usuario u JOIN empresa e ON e.id_empresa = u.fk_idempresa
		SET u.adeudo = ROUND(u.adeudo - ?, 2), u.estado_usuariofk = IF(? - ? <= 0, e.fk_estado_activo, e.fk_estado_adeudo) WHERE u.id_usuario = ?`, precio, adeudo, precio, idUsuario)
	return err
}

func (s *servidor) cancelarContrato(w http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	id, err := idRuta(r)
	if err != nil {
		return nil, err
	}
	var d struct{ Motivo string }
	if err := leer(w, r, &d); err != nil {
		return nil, err
	}
	d.Motivo = strings.TrimSpace(d.Motivo)
	if n := largo(d.Motivo); n < 3 || n > 255 {
		return nil, fallo(http.StatusBadRequest, "Escribe por qué se cancela.")
	}
	ahora := s.ahora()
	return s.ok(s.transaccion(r.Context(), func(tx *sql.Tx) error {
		if _, _, err := bloquear(r.Context(), tx, id, alcanceContrato(e)); err != nil {
			return err
		}
		var idCargo int64
		var pagado dinero
		err := tx.QueryRowContext(r.Context(), `SELECT id_cargo, pagado FROM cargo WHERE solicitudfk = ? FOR UPDATE`, id).Scan(&idCargo, &pagado)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if pagado > 0 {
			return fallo(http.StatusConflict, "El cliente ya pagó "+pagado.pesos()+" de la instalación. Primero pide la cancelación de ese pago; cuando el dueño la apruebe podrás cancelar el contrato.")
		}
		if idCargo > 0 {
			if _, err := tx.ExecContext(r.Context(), `UPDATE cargo SET fecha_cancelacion = ?, cancelo = ?, motivo_cancelacion = ? WHERE id_cargo = ?`, ahora, e.Nombre, d.Motivo, idCargo); err != nil {
				return err
			}
			if err := auditar(r.Context(), tx, e.actor(), "cargo", idCargo, "cancelar", map[string]any{"motivo": d.Motivo, "contrato": id}, ahora); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(r.Context(), `UPDATE solicitud_contrato SET estado = 'CANCELADO', motivo_cancelacion = ?, atendido_por = ?, fecha_cierre = ?
			WHERE id_solicitud = ?`, d.Motivo, e.ID, ahora, id)
		if err != nil {
			return err
		}
		return anotarContrato(r.Context(), tx, id, "CANCELADO", e.Nombre, nil, ahora)
	}))
}

type medida struct {
	Nombre     string `json:"nombre"`
	Total      int    `json:"total"`
	Instalados int    `json:"instalados"`
}

func (s *servidor) medir(ctx context.Context, consulta string, args ...any) ([]medida, error) {
	filas, err := s.db.QueryContext(ctx, consulta, args...)
	if err != nil {
		return nil, err
	}
	defer filas.Close()
	lista := []medida{}
	for filas.Next() {
		var m medida
		if err := filas.Scan(&m.Nombre, &m.Total, &m.Instalados); err != nil {
			return nil, err
		}
		lista = append(lista, m)
	}
	return lista, filas.Err()
}

// estadisticasContratos mide los contratos levantados en el periodo, por persona, colonia y plan.
func (s *servidor) estadisticasContratos(_ http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	desde, fin, err := s.rango(r)
	if err != nil {
		return nil, err
	}
	ctx := r.Context()
	const cuentas = `COUNT(*) AS total, SUM(k.estado = 'COMPLETADO') AS instalados`
	const periodo = ` WHERE k.fk_idempresa = ? AND k.fecha_creacion >= ? AND k.fecha_creacion < ? `
	const orden = ` ORDER BY total DESC, instalados DESC, nombre`

	var total, instalados, pendientes, cancelados, web int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(k.estado = 'COMPLETADO'), 0), COALESCE(SUM(k.estado NOT IN ('COMPLETADO','CANCELADO')), 0),
		COALESCE(SUM(k.estado = 'CANCELADO'), 0), COALESCE(SUM(k.levantado_por IS NULL), 0) FROM solicitud_contrato k`+periodo, e.Empresa, desde, fin).
		Scan(&total, &instalados, &pendientes, &cancelados, &web); err != nil {
		return nil, err
	}
	res := map[string]any{"total": total, "instalados": instalados, "pendientes": pendientes, "cancelados": cancelados, "web": web}
	for clave, consulta := range map[string]string{
		"personas": `SELECT COALESCE(CONCAT(p.nombre, ' ', p.apellidos), 'Clientes desde la página') AS nombre, ` + cuentas +
			` FROM solicitud_contrato k LEFT JOIN cliente p ON p.id = k.levantado_por` + periodo + `GROUP BY k.levantado_por, p.nombre, p.apellidos` + orden,
		"colonias": `SELECT c.comentario AS nombre, ` + cuentas +
			` FROM solicitud_contrato k JOIN colonia c ON c.id = k.coloniafk` + periodo + `GROUP BY c.id, c.comentario` + orden,
		"planes": `SELECT COALESCE(k.plan_nombre, 'Sin plan elegido') AS nombre, ` + cuentas +
			` FROM solicitud_contrato k` + periodo + `GROUP BY k.plan_nombre` + orden,
	} {
		if res[clave], err = s.medir(ctx, consulta, e.Empresa, desde, fin); err != nil {
			return nil, err
		}
	}

	// Los seis meses que terminan en el periodo elegido, incluidos los que quedaron en cero.
	ultimo := fin.AddDate(0, 0, -1)
	primero := time.Date(ultimo.Year(), ultimo.Month()-5, 1, 0, 0, 0, 0, s.zona)
	mensual, err := s.medir(ctx, `SELECT DATE_FORMAT(k.fecha_creacion, '%Y-%m') AS nombre, `+cuentas+
		` FROM solicitud_contrato k`+periodo+`GROUP BY 1`, e.Empresa, primero, primero.AddDate(0, 6, 0))
	if err != nil {
		return nil, err
	}
	meses := make([]medida, 6)
	for i := range meses {
		f := primero.AddDate(0, i, 0)
		meses[i].Nombre = fmt.Sprintf("%04d-%02d", f.Year(), f.Month())
		for _, m := range mensual {
			if m.Nombre == meses[i].Nombre {
				meses[i] = m
			}
		}
	}
	res["meses"] = meses
	return res, nil
}

// pendientesTecnico alimenta los contadores de su panel: lo que tiene abierto de cada tipo.
func (s *servidor) pendientesTecnico(_ http.ResponseWriter, r *http.Request, t tecnico) (any, error) {
	var reportes, instalaciones int
	err := s.db.QueryRowContext(r.Context(), `SELECT (SELECT COUNT(*) FROM ticket WHERE tecnicofk = ? AND estado <> 'CERRADO'),
		(SELECT COUNT(*) FROM solicitud_contrato k WHERE k.tecnicofk = ? AND `+contratoAbierto+`)`, t.ID, t.ID).Scan(&reportes, &instalaciones)
	return map[string]int{"reportes": reportes, "instalaciones": instalaciones}, err
}
