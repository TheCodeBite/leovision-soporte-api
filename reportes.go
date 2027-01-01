package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Cada pestaña agrupa uno o más estados del ticket.
var (
	gruposAdministrador = map[string]string{
		"pendientes": "'PENDIENTE'", "asignados": "'ASIGNADO'", "proceso": "'TOMADO','ATENDIENDO'", "finalizados": "'CERRADO'",
	}
	gruposTecnico = map[string]string{
		"pendientes": "'ASIGNADO'", "tomados": "'TOMADO'", "atendiendo": "'ATENDIENDO'", "finalizados": "'CERRADO'",
	}
)

const porPagina = 30

type ticket struct {
	ID          int64      `json:"id"`
	Estado      string     `json:"estado"`
	Fallo       string     `json:"fallo"`
	Telefono    string     `json:"telefono"`
	Descripcion *string    `json:"descripcion"`
	Solucion    *string    `json:"solucion"`
	Cliente     string     `json:"cliente"`
	Direccion   *string    `json:"direccion"`
	Referencia  *string    `json:"referencia"`
	Mapa        *string    `json:"mapa"`
	Serie       *string    `json:"serie"`
	Colonia     colonia    `json:"colonia"`
	CreadoPor   string     `json:"creadoPor"`
	IDTecnico   *int64     `json:"idTecnico"`
	Tecnico     *string    `json:"tecnico"`
	Creado      time.Time  `json:"creado"`
	Asignado    *time.Time `json:"asignado"`
	Tomado      *time.Time `json:"tomado"`
	Atendiendo  *time.Time `json:"atendiendo"`
	Cerrado     *time.Time `json:"cerrado"`
	Historial   []evento   `json:"historial,omitempty"`
	Gestiona    bool       `json:"gestiona"` // Solo en el detalle: quien consulta puede asignarlo o avanzarlo.

	// Solo en el detalle
	Incidencias []string `json:"incidencias,omitempty"` // Lo que reportó el cliente. Vacío: desconoce la causa.
	Hallazgos   []string `json:"hallazgos,omitempty"`   // Lo que encontró el técnico.
	Diagnostico *string  `json:"diagnostico"`
	Cargo       *cargo   `json:"cargo"`   // null y cerrado: es anterior a este módulo y no tiene información de cobro.
	VeCobro     bool     `json:"veCobro"` // Quien consulta puede ver los importes.
	IDCliente   int64    `json:"idCliente"`
	creadoPor   int64

	Padre     *int64  `json:"padre"`      // Ticket cerrado al que da seguimiento.
	SinCosto  bool    `json:"sinCosto"`   // Mismo fallo que el anterior: lo reportado no se vuelve a cobrar.
	Dia       *string `json:"programado"` // AAAA-MM-DD de la próxima visita, si se reagendó.
	Horario   *string `json:"horario"`    // MANANA, TARDE o null = cualquier hora.
	Reagendas int     `json:"reagendas"`
	Hilo      []nodo  `json:"hilo,omitempty"` // Solo en el detalle: la orden original con sus visitas y seguimientos.
}

type evento struct {
	Estado  string    `json:"estado"`
	Actor   string    `json:"actor"`
	Tecnico *string   `json:"tecnico"`
	Fecha   time.Time `json:"fecha"`
}

// textoFallo junta las incidencias que reportó el cliente.
const textoFallo = `COALESCE((SELECT GROUP_CONCAT(tf.descripcion ORDER BY ti.id SEPARATOR ', ') FROM ticket_incidencia ti JOIN tipo_fallo tf ON tf.id_tipo_fallo = ti.tipo_fallofk
		WHERE ti.ticketfk = k.id_ticket AND ti.etapa = 'REPORTADA'), f.descripcion, 'El cliente desconoce la causa')`

const consultaTicket = `SELECT k.id_ticket, k.estado, ` + textoFallo + `, k.telefono_contacto, k.descripcion, k.solucion,
		CONCAT(u.nombre, ' ', u.apellido), u.direccion, u.referencia, u.url, i.sn, c.id, c.comentario,
		CONCAT(p.nombre, ' ', p.apellidos), t.id_tecnico, CONCAT(t.nombre, ' ', t.apellidos),
		k.fecha_creacion, k.fecha_asignacion, k.fecha_tomado, k.fecha_atendiendo, k.fecha_cierre, k.diagnostico, k.usuariofk, k.creado_por,
		k.ticket_padrefk, k.sin_costo, DATE_FORMAT(k.fecha_programada, '%Y-%m-%d'), k.horario_programado, (SELECT COUNT(*) FROM ticket_reagenda r WHERE r.ticketfk = k.id_ticket)
	FROM ticket k
	LEFT JOIN tipo_fallo f ON f.id_tipo_fallo = k.tipo_fallofk
	JOIN usuario u ON u.id_usuario = k.usuariofk
	JOIN colonia c ON c.id = k.coloniafk
	JOIN cliente p ON p.id = k.creado_por
	LEFT JOIN internet_servicio i ON i.id = u.internet_servicio
	LEFT JOIN tecnico t ON t.id_tecnico = k.tecnicofk `

func leerTicket(f interface{ Scan(...any) error }) (ticket, error) {
	var k ticket
	err := f.Scan(&k.ID, &k.Estado, &k.Fallo, &k.Telefono, &k.Descripcion, &k.Solucion, &k.Cliente, &k.Direccion, &k.Referencia,
		&k.Mapa, &k.Serie, &k.Colonia.ID, &k.Colonia.Nombre, &k.CreadoPor, &k.IDTecnico, &k.Tecnico,
		&k.Creado, &k.Asignado, &k.Tomado, &k.Atendiendo, &k.Cerrado, &k.Diagnostico, &k.IDCliente, &k.creadoPor,
		&k.Padre, &k.SinCosto, &k.Dia, &k.Horario, &k.Reagendas)
	return k, err
}

// alcance limita qué tickets aparecen en el tablero de cada quien.
type alcance struct {
	donde string
	args  []any
}

// alcanceGestion: lo que puede asignar, reagendar y resolver. El administrador, en sus colonias; el dueño, en toda su empresa.
func alcanceGestion(e empleado) alcance {
	if e.Puesto == puestoDueno {
		return alcance{`k.fk_idempresa = ?`, []any{e.Empresa}}
	}
	return alcance{`k.fk_idempresa = ? AND k.coloniafk IN (SELECT ac.coloniafk FROM administrador_colonia ac WHERE ac.clientefk = ?)`, []any{e.Empresa, e.ID}}
}

// alcanceCobrador: solo lo que él mismo levantó.
func alcanceCobrador(e empleado) alcance {
	return alcance{`k.fk_idempresa = ? AND k.creado_por = ?`, []any{e.Empresa, e.ID}}
}

func alcancePersonal(e empleado) alcance {
	if e.Puesto == puestoCobrador {
		return alcanceCobrador(e)
	}
	return alcanceGestion(e)
}

func alcanceTecnico(t tecnico) alcance { return alcance{`k.tecnicofk = ?`, []any{t.ID}} }

// rango lee ?desde y ?hasta (AAAA-MM-DD). Sin fechas usa del día 1 al último del mes actual.
// Regresa el fin como el día siguiente, para comparar con "menor que".
func (s *servidor) rango(r *http.Request) (time.Time, time.Time, error) {
	q, hoy := r.URL.Query(), s.ahora()
	desde := time.Date(hoy.Year(), hoy.Month(), 1, 0, 0, 0, 0, s.zona)
	hasta := desde.AddDate(0, 1, -1)
	for clave, destino := range map[string]*time.Time{"desde": &desde, "hasta": &hasta} {
		if v := q.Get(clave); v != "" {
			f, err := time.ParseInLocation("2006-01-02", v, s.zona)
			if err != nil || f.Year() < 2000 || f.Year() > 2100 {
				return desde, hasta, fallo(http.StatusBadRequest, "La fecha no es válida.")
			}
			*destino = f
		}
	}
	if hasta.Before(desde) {
		return desde, hasta, fallo(http.StatusBadRequest, "La fecha final debe ser igual o posterior a la inicial.")
	}
	return desde, hasta.AddDate(0, 0, 1), nil
}

func (s *servidor) listarTickets(r *http.Request, a alcance, grupos map[string]string) (any, error) {
	q := r.URL.Query()
	estados, ok := grupos[q.Get("grupo")]
	if !ok {
		return nil, fallo(http.StatusBadRequest, "El grupo de reportes no es válido.")
	}
	donde := "WHERE " + a.donde + " AND k.estado IN (" + estados + ")"
	args := append([]any{}, a.args...)
	if q.Get("grupo") == "finalizados" {
		desde, fin, err := s.rango(r)
		if err != nil {
			return nil, err
		}
		donde += " AND k.fecha_cierre >= ? AND k.fecha_cierre < ?"
		args = append(args, desde, fin)
	}
	if c, _ := strconv.ParseInt(q.Get("colonia"), 10, 64); c > 0 {
		donde += " AND k.coloniafk = ?"
		args = append(args, c)
	}
	if b := strings.TrimSpace(q.Get("buscar")); b != "" {
		patron := "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(b) + "%"
		donde += ` AND (k.id_ticket = ? OR CONCAT(u.nombre, ' ', u.apellido) LIKE ? OR k.telefono_contacto LIKE ? OR ` + textoFallo + ` LIKE ? OR CONCAT(t.nombre, ' ', t.apellidos) LIKE ?)`
		numero, _ := strconv.ParseInt(strings.TrimLeft(b, "#0"), 10, 64)
		args = append(args, numero, patron, patron, patron, patron)
	}
	var total int
	if err := s.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM ticket k
		JOIN usuario u ON u.id_usuario = k.usuariofk LEFT JOIN tipo_fallo f ON f.id_tipo_fallo = k.tipo_fallofk
		LEFT JOIN tecnico t ON t.id_tecnico = k.tecnicofk `+donde, args...).Scan(&total); err != nil {
		return nil, err
	}
	// Lo abierto se atiende por antigüedad, y lo que se reagendó para otro día va al final; lo finalizado, del más reciente al más viejo.
	orden := "ORDER BY COALESCE(k.fecha_programada > '" + s.ahora().Format("2006-01-02") + "', 0), COALESCE(k.fecha_programada, DATE(k.fecha_creacion)), k.fecha_creacion, k.id_ticket"
	if q.Get("grupo") == "finalizados" {
		orden = "ORDER BY k.fecha_cierre DESC, k.id_ticket DESC"
	}
	pagina, _ := strconv.Atoi(q.Get("pagina"))
	filas, err := s.db.QueryContext(r.Context(), consultaTicket+donde+" "+orden+" LIMIT ? OFFSET ?", append(args, porPagina, max(pagina, 0)*porPagina)...)
	if err != nil {
		return nil, err
	}
	defer filas.Close()
	lista := []ticket{}
	for filas.Next() {
		k, err := leerTicket(filas)
		if err != nil {
			return nil, err
		}
		lista = append(lista, k)
	}
	return map[string]any{"total": total, "porPagina": porPagina, "reportes": lista}, filas.Err()
}

// detalle busca un ticket por su número. Cualquiera puede consultarlo si es de su misma empresa;
// "propio" indica sobre cuáles puede además trabajar.
func (s *servidor) detalle(r *http.Request, empresa int64, propio alcance) (ticket, error) {
	var k ticket
	id, err := idRuta(r)
	if err != nil {
		return k, err
	}
	k, err = leerTicket(s.db.QueryRowContext(r.Context(), consultaTicket+"WHERE k.id_ticket = ? AND k.fk_idempresa = ?", id, empresa))
	if errors.Is(err, sql.ErrNoRows) {
		return k, fallo(http.StatusNotFound, fmt.Sprintf("No encontramos el ticket #%d en tu empresa.", id))
	}
	if err != nil {
		return k, err
	}
	if err := s.db.QueryRowContext(r.Context(), "SELECT EXISTS(SELECT 1 FROM ticket k WHERE k.id_ticket = ? AND "+propio.donde+")",
		append([]any{id}, propio.args...)...).Scan(&k.Gestiona); err != nil {
		return k, err
	}
	filas, err := s.db.QueryContext(r.Context(), `SELECT h.estado, h.actor, CONCAT(t.nombre, ' ', t.apellidos), h.fecha
		FROM ticket_historial h LEFT JOIN tecnico t ON t.id_tecnico = h.tecnicofk WHERE h.ticketfk = ? ORDER BY h.id`, id)
	if err != nil {
		return k, err
	}
	defer filas.Close()
	for filas.Next() {
		var ev evento
		if err := filas.Scan(&ev.Estado, &ev.Actor, &ev.Tecnico, &ev.Fecha); err != nil {
			return k, err
		}
		k.Historial = append(k.Historial, ev)
	}
	if err := filas.Err(); err != nil {
		return k, err
	}
	inc, err := s.db.QueryContext(r.Context(), `SELECT i.etapa, f.descripcion FROM ticket_incidencia i JOIN tipo_fallo f ON f.id_tipo_fallo = i.tipo_fallofk WHERE i.ticketfk = ? ORDER BY i.id`, id)
	if err != nil {
		return k, err
	}
	defer inc.Close()
	for inc.Next() {
		var etapa, nombre string
		if err := inc.Scan(&etapa, &nombre); err != nil {
			return k, err
		}
		if etapa == "REPORTADA" {
			k.Incidencias = append(k.Incidencias, nombre)
		} else {
			k.Hallazgos = append(k.Hallazgos, nombre)
		}
	}
	if err := inc.Err(); err != nil {
		return k, err
	}
	k.Hilo, err = s.hilo(r.Context(), id)
	return k, err
}

type conteoColonia struct {
	colonia
	Total int `json:"total"`
}

type grupoResumen struct {
	Total    int             `json:"total"`
	Colonias []conteoColonia `json:"colonias"`
}

// resumir cuenta los tickets por pestaña y colonia, incluidas las colonias en cero.
// Los cerrados solo cuentan si se cerraron dentro del rango de fechas pedido.
func (s *servidor) resumir(r *http.Request, grupos map[string]string, colonias, tickets string, args ...any) (any, error) {
	desde, fin, err := s.rango(r)
	if err != nil {
		return nil, err
	}
	tickets += ` AND (k.estado <> 'CERRADO' OR (k.fecha_cierre >= ? AND k.fecha_cierre < ?))`
	args = append(args, desde, fin)
	filas, err := s.db.QueryContext(r.Context(), `SELECT c.id, c.comentario, k.estado, COUNT(k.id_ticket)
		FROM (`+colonias+`) z JOIN colonia c ON c.id = z.coloniafk
		LEFT JOIN ticket k ON k.coloniafk = c.id AND `+tickets+`
		GROUP BY c.id, c.comentario, k.estado ORDER BY c.comentario, c.id`, args...)
	if err != nil {
		return nil, err
	}
	defer filas.Close()
	res := map[string]*grupoResumen{}
	for g := range grupos {
		res[g] = &grupoResumen{Colonias: []conteoColonia{}}
	}
	for filas.Next() {
		var c colonia
		var estado sql.NullString
		var n int
		if err := filas.Scan(&c.ID, &c.Nombre, &estado, &n); err != nil {
			return nil, err
		}
		for g, estados := range grupos {
			lista := &res[g].Colonias
			if i := len(*lista); i == 0 || (*lista)[i-1].ID != c.ID {
				*lista = append(*lista, conteoColonia{colonia: c})
			}
			if estado.Valid && strings.Contains(estados, "'"+estado.String+"'") {
				(*lista)[len(*lista)-1].Total += n
				res[g].Total += n
			}
		}
	}
	return res, filas.Err()
}

func (s *servidor) resumenPersonal(_ http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	if e.Puesto == puestoCobrador {
		return s.resumir(r, gruposAdministrador,
			`SELECT coloniafk FROM cliente_colonias WHERE clientefk = ? UNION SELECT coloniafk FROM ticket WHERE creado_por = ?`,
			`k.fk_idempresa = ? AND k.creado_por = ?`, e.ID, e.ID, e.Empresa, e.ID)
	}
	if e.Puesto == puestoDueno {
		return s.resumir(r, gruposAdministrador, `SELECT id AS coloniafk FROM colonia WHERE fk_idempresa = ?`, `k.fk_idempresa = ?`, e.Empresa, e.Empresa)
	}
	return s.resumir(r, gruposAdministrador,
		`SELECT DISTINCT coloniafk FROM administrador_colonia WHERE clientefk = ?`, `k.fk_idempresa = ?`, e.ID, e.Empresa)
}

func (s *servidor) resumenTecnico(_ http.ResponseWriter, r *http.Request, t tecnico) (any, error) {
	return s.resumir(r, gruposTecnico,
		`SELECT coloniafk FROM tecnico_colonia WHERE tecnicofk = ? UNION SELECT coloniafk FROM ticket WHERE tecnicofk = ?`,
		`k.tecnicofk = ?`, t.ID, t.ID, t.ID)
}

func (s *servidor) reportesPersonal(_ http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	return s.listarTickets(r, alcancePersonal(e), gruposAdministrador)
}

func (s *servidor) reportesTecnico(_ http.ResponseWriter, r *http.Request, t tecnico) (any, error) {
	return s.listarTickets(r, alcanceTecnico(t), gruposTecnico)
}

func (s *servidor) detallePersonal(_ http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	return s.fichaPersonal(r, e)
}

func (s *servidor) detalleTecnico(_ http.ResponseWriter, r *http.Request, t tecnico) (any, error) {
	return s.fichaTecnicoTicket(r, t)
}

// tiposFallo: el catálogo con el precio de la empresa, para decirle al cliente cuánto cuesta y cobrarle ahí mismo.
func (s *servidor) tiposFallo(_ http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	return s.servicios(r.Context(), e.Empresa)
}

// condicionCliente limita los clientes a las colonias del cobrador o del administrador.
// El dueño consulta los de toda su empresa. Siempre recibe: cliente, empresa, empleado.
func condicionCliente(e empleado) string {
	if e.Puesto == puestoDueno {
		return `u.id_usuario = ? AND u.fk_idempresa = ? AND ? > 0`
	}
	tabla := "administrador_colonia"
	if e.Puesto == puestoCobrador {
		tabla = "cliente_colonias"
	}
	return `u.id_usuario = ? AND u.fk_idempresa = ? AND u.coloniafk IN (SELECT z.coloniafk FROM ` + tabla + ` z WHERE z.clientefk = ?)`
}

// historialCliente lista todos los reportes de un cliente, del más reciente al más viejo.
func (s *servidor) historialCliente(_ http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	id, err := idRuta(r)
	if err != nil {
		return nil, err
	}
	filas, err := s.db.QueryContext(r.Context(), consultaTicket+"WHERE "+condicionCliente(e)+
		" AND k.fk_idempresa = u.fk_idempresa ORDER BY k.id_ticket DESC LIMIT 200", id, e.Empresa, e.ID)
	if err != nil {
		return nil, err
	}
	defer filas.Close()
	lista := []ticket{}
	for filas.Next() {
		k, err := leerTicket(filas)
		if err != nil {
			return nil, err
		}
		lista = append(lista, k)
	}
	return lista, filas.Err()
}

// reportesAbiertos avisa si el cliente ya tiene un ticket sin cerrar.
func (s *servidor) reportesAbiertos(_ http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	id, err := idRuta(r)
	if err != nil {
		return nil, err
	}
	filas, err := s.db.QueryContext(r.Context(), `SELECT k.id_ticket, k.estado, `+textoFallo+`, k.fecha_creacion
		FROM ticket k JOIN usuario u ON u.id_usuario = k.usuariofk LEFT JOIN tipo_fallo f ON f.id_tipo_fallo = k.tipo_fallofk
		WHERE `+condicionCliente(e)+` AND k.estado <> 'CERRADO' ORDER BY k.id_ticket`, id, e.Empresa, e.ID)
	if err != nil {
		return nil, err
	}
	defer filas.Close()
	type abierto struct {
		ID     int64     `json:"id"`
		Estado string    `json:"estado"`
		Fallo  string    `json:"fallo"`
		Creado time.Time `json:"creado"`
	}
	lista := []abierto{}
	for filas.Next() {
		var a abierto
		if err := filas.Scan(&a.ID, &a.Estado, &a.Fallo, &a.Creado); err != nil {
			return nil, err
		}
		lista = append(lista, a)
	}
	return lista, filas.Err()
}

func textoOpcional(t string) any {
	if t = strings.TrimSpace(t); t == "" {
		return nil
	}
	return t
}

func (s *servidor) crearReporte(w http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	var d struct {
		IdUsuario, IdTipoFallo, IdTecnico int64
		IdPadre                           int64  // Ticket cerrado al que da seguimiento.
		SinCosto                          bool   // Es el mismo fallo de ese ticket: no se vuelve a cobrar.
		Pago                              *cobro // Lo que dejó pagado en oficina.
		IdsFallo                          []int64
		DesconoceFallo                    bool // El cliente no sabe qué falla: es válido y no es lo mismo que olvidar elegir.
		Telefono, Descripcion             string
	}
	if err := leer(w, r, &d); err != nil {
		return nil, err
	}
	telefono := normalizarTelefono(d.Telefono)
	if telefono == "" {
		return nil, fallo(http.StatusBadRequest, "El teléfono de contacto debe tener 10 dígitos.")
	}
	if utf8.RuneCountInString(d.Descripcion) > 2000 {
		return nil, fallo(http.StatusBadRequest, "La descripción no puede pasar de 2000 caracteres.")
	}
	if d.IdTecnico != 0 && !e.Asigna {
		return nil, errPermiso
	}
	if d.IdTipoFallo > 0 {
		d.IdsFallo = append(d.IdsFallo, d.IdTipoFallo)
	}
	fallos := unicos(d.IdsFallo)
	switch {
	case len(fallos) == 0 && !d.DesconoceFallo:
		return nil, fallo(http.StatusBadRequest, "Elige qué falla, o marca que el cliente no sabe la causa.")
	case len(fallos) > 0 && d.DesconoceFallo:
		return nil, fallo(http.StatusBadRequest, "Elige las fallas o marca que el cliente no sabe la causa, no las dos cosas.")
	case len(fallos) > 8:
		return nil, fallo(http.StatusBadRequest, "Elige como máximo 8 fallas.")
	}
	paga := d.Pago != nil && d.Pago.Monto != 0
	switch {
	case d.SinCosto && d.IdPadre == 0:
		return nil, fallo(http.StatusBadRequest, "Solo un seguimiento se levanta sin costo.")
	case d.SinCosto && paga:
		return nil, fallo(http.StatusBadRequest, "Si es el mismo fallo no se cobra otra vez. Quita el pago o márcalo con costo.")
	case paga && len(fallos) == 0:
		return nil, fallo(http.StatusBadRequest, "Para cobrar ahora, elige qué se va a hacer.")
	}
	var primero any
	if len(fallos) > 0 {
		primero = fallos[0]
	}
	ahora := s.ahora()
	var id, idPago int64
	// Si la misma petición llega dos veces, se responde con el ticket que ya se pagó.
	repetido := func() (bool, error) {
		if !paga {
			return false, nil
		}
		err := s.db.QueryRowContext(r.Context(), `SELECT g.ticketfk, p.id_pago FROM pago_adicional p JOIN pago_adicional_cargo z ON z.pagofk = p.id_pago JOIN cargo g ON g.id_cargo = z.cargofk
			WHERE p.clave = ? AND p.recibido_por = ? AND g.ticketfk IS NOT NULL LIMIT 1`, strings.TrimSpace(d.Pago.Clave), e.ID).Scan(&id, &idPago)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return err == nil, err
	}
	if si, err := repetido(); si || err != nil {
		return map[string]any{"id": id, "creado": ahora, "idPago": idPago}, err
	}
	err := s.transaccion(r.Context(), func(tx *sql.Tx) error {
		if err := revisarPadre(r.Context(), tx, e, d.IdPadre, d.IdUsuario); err != nil {
			return err
		}
		res, err := tx.ExecContext(r.Context(), `INSERT INTO ticket
				(usuariofk, coloniafk, fk_idempresa, ticket_padrefk, sin_costo, tipo_fallofk, telefono_contacto, descripcion, estado, creado_por, fecha_creacion)
			SELECT u.id_usuario, u.coloniafk, u.fk_idempresa, NULLIF(?, 0), ?, (SELECT f.id_tipo_fallo FROM tipo_fallo f WHERE f.id_tipo_fallo = ?), ?, ?, 'PENDIENTE', ?, ?
			FROM usuario u WHERE `+condicionCliente(e),
			d.IdPadre, d.SinCosto, primero, telefono, textoOpcional(d.Descripcion), e.ID, ahora, d.IdUsuario, e.Empresa, e.ID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fallo(http.StatusBadRequest, "Elige un cliente de tus colonias.")
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		if err := anotarFallos(r.Context(), tx, id, "REPORTADA", fallos); err != nil {
			return err
		}
		if d.SinCosto && !e.actor().Autoriza {
			if f, err := fijosReportados(r.Context(), tx, id, e.Empresa); err != nil {
				return err
			} else if len(f) > 0 {
				return fallo(http.StatusForbidden, "“"+f[0].Nombre+"” siempre se cobra. Solo tu administrador lo puede dejar sin costo.")
			}
		}
		if paga {
			if idPago, err = cobrarOrden(r.Context(), tx, e.actor(), id, *d.Pago, ahora); err != nil {
				return err
			}
		}
		if err := anotar(r.Context(), tx, id, "PENDIENTE", e.Nombre, nil, ahora); err != nil || d.IdTecnico == 0 {
			return err
		}
		var idColonia int64
		if err := tx.QueryRowContext(r.Context(), `SELECT coloniafk FROM ticket WHERE id_ticket = ?`, id).Scan(&idColonia); err != nil {
			return err
		}
		return entregarTicket(r.Context(), tx, e, id, d.IdTecnico, idColonia, ahora)
	})
	if duplicado(err) || errors.Is(err, errRepetido) {
		if si, otro := repetido(); si {
			err = otro
		}
	}
	return map[string]any{"id": id, "creado": ahora, "idPago": idPago}, err
}

func (s *servidor) asignarReporte(w http.ResponseWriter, r *http.Request, e empleado) (any, error) {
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
		var estado string
		var idColonia int64
		var actual sql.NullInt64
		a := alcanceGestion(e)
		err := tx.QueryRowContext(r.Context(), `SELECT k.estado, k.coloniafk, k.tecnicofk FROM ticket k WHERE k.id_ticket = ? AND `+a.donde+` FOR UPDATE`,
			append([]any{id}, a.args...)...).Scan(&estado, &idColonia, &actual)
		if errors.Is(err, sql.ErrNoRows) {
			return fallo(http.StatusNotFound, "No encontramos ese reporte.")
		}
		if err != nil {
			return err
		}
		if estado == "CERRADO" {
			return fallo(http.StatusConflict, "Ese reporte ya está cerrado.")
		}
		if actual.Valid && actual.Int64 == d.IdTecnico {
			return fallo(http.StatusConflict, "Ese técnico ya tiene asignado este reporte.")
		}
		return entregarTicket(r.Context(), tx, e, id, d.IdTecnico, idColonia, ahora)
	}))
}

// entregarTicket pone el reporte en manos del técnico, al levantarlo o después.
func entregarTicket(ctx context.Context, tx *sql.Tx, e empleado, id, idTecnico, idColonia int64, ahora time.Time) error {
	if apto, err := tecnicoApto(ctx, tx, e, idTecnico, idColonia); err != nil {
		return err
	} else if !apto {
		return fallo(http.StatusBadRequest, "Ese técnico no está activo o no tiene asignada la colonia del cliente.")
	}
	// Al reasignar, el nuevo técnico empieza el proceso desde el principio.
	if _, err := tx.ExecContext(ctx, `UPDATE ticket SET estado = 'ASIGNADO', tecnicofk = ?, asignado_por = ?, fecha_asignacion = ?,
		fecha_tomado = NULL, fecha_atendiendo = NULL WHERE id_ticket = ?`, idTecnico, e.ID, ahora, id); err != nil {
		return err
	}
	return anotar(ctx, tx, id, "ASIGNADO", e.Nombre, idTecnico, ahora)
}

func (s *servidor) tomarReporte(_ http.ResponseWriter, r *http.Request, t tecnico) (any, error) {
	return s.avanzar(r, t, "ASIGNADO", "TOMADO", "fecha_tomado")
}

func (s *servidor) atenderReporte(_ http.ResponseWriter, r *http.Request, t tecnico) (any, error) {
	return s.avanzar(r, t, "TOMADO", "ATENDIENDO", "fecha_atendiendo")
}

// avanzar mueve el ticket un paso. La condición del estado anterior evita saltos y dobles clics.
func (s *servidor) avanzar(r *http.Request, t tecnico, desde, hasta, columna string) (any, error) {
	id, err := idRuta(r)
	if err != nil {
		return nil, err
	}
	ahora := s.ahora()
	return s.ok(s.transaccion(r.Context(), func(tx *sql.Tx) error {
		res, err := tx.ExecContext(r.Context(), fmt.Sprintf(`UPDATE ticket SET estado = ?, %s = ?
			WHERE id_ticket = ? AND tecnicofk = ? AND estado = ?`, columna), hasta, ahora, id, t.ID, desde)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fallo(http.StatusConflict, "Este reporte cambió de estado o ya no está asignado a ti. Actualiza la lista.")
		}
		return anotar(r.Context(), tx, id, hasta, t.Nombre, t.ID, ahora)
	}))
}

func anotar(ctx context.Context, tx *sql.Tx, id int64, estado, actor string, idTecnico any, fecha time.Time) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO ticket_historial (ticketfk, estado, actor, tecnicofk, fecha) VALUES (?, ?, ?, ?, ?)`,
		id, estado, actor, idTecnico, fecha)
	return err
}

func (s *servidor) ok(err error) (any, error) { return map[string]bool{"ok": true}, err }

func (s *servidor) transaccion(ctx context.Context, f func(*sql.Tx) error) error {
	// READ COMMITTED: después de apartar una fila, se lee lo último que se guardó.
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := f(tx); err != nil {
		return err
	}
	return tx.Commit()
}
