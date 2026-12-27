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
}

type evento struct {
	Estado  string    `json:"estado"`
	Actor   string    `json:"actor"`
	Tecnico *string   `json:"tecnico"`
	Fecha   time.Time `json:"fecha"`
}

const consultaTicket = `SELECT k.id_ticket, k.estado, f.descripcion, k.telefono_contacto, k.descripcion, k.solucion,
		CONCAT(u.nombre, ' ', u.apellido), u.direccion, u.referencia, u.url, i.sn, c.id, c.comentario,
		CONCAT(p.nombre, ' ', p.apellidos), t.id_tecnico, CONCAT(t.nombre, ' ', t.apellidos),
		k.fecha_creacion, k.fecha_asignacion, k.fecha_tomado, k.fecha_atendiendo, k.fecha_cierre
	FROM ticket k
	JOIN tipo_fallo f ON f.id_tipo_fallo = k.tipo_fallofk
	JOIN usuario u ON u.id_usuario = k.usuariofk
	JOIN colonia c ON c.id = k.coloniafk
	JOIN cliente p ON p.id = k.creado_por
	LEFT JOIN internet_servicio i ON i.id = u.internet_servicio
	LEFT JOIN tecnico t ON t.id_tecnico = k.tecnicofk `

func leerTicket(f interface{ Scan(...any) error }) (ticket, error) {
	var k ticket
	err := f.Scan(&k.ID, &k.Estado, &k.Fallo, &k.Telefono, &k.Descripcion, &k.Solucion, &k.Cliente, &k.Direccion, &k.Referencia,
		&k.Mapa, &k.Serie, &k.Colonia.ID, &k.Colonia.Nombre, &k.CreadoPor, &k.IDTecnico, &k.Tecnico,
		&k.Creado, &k.Asignado, &k.Tomado, &k.Atendiendo, &k.Cerrado)
	return k, err
}

// alcance limita qué tickets aparecen en el tablero de cada quien.
type alcance struct {
	donde string
	args  []any
}

func alcanceAdministrador(e empleado) alcance {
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
	return alcanceAdministrador(e)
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
		donde += ` AND (k.id_ticket = ? OR CONCAT(u.nombre, ' ', u.apellido) LIKE ? OR k.telefono_contacto LIKE ? OR f.descripcion LIKE ? OR CONCAT(t.nombre, ' ', t.apellidos) LIKE ?)`
		numero, _ := strconv.ParseInt(strings.TrimLeft(b, "#0"), 10, 64)
		args = append(args, numero, patron, patron, patron, patron)
	}
	var total int
	if err := s.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM ticket k
		JOIN usuario u ON u.id_usuario = k.usuariofk JOIN tipo_fallo f ON f.id_tipo_fallo = k.tipo_fallofk
		LEFT JOIN tecnico t ON t.id_tecnico = k.tecnicofk `+donde, args...).Scan(&total); err != nil {
		return nil, err
	}
	// Lo abierto se atiende por antigüedad; lo finalizado se consulta del más reciente al más viejo.
	orden := "ORDER BY k.fecha_creacion, k.id_ticket"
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
func (s *servidor) detalle(r *http.Request, empresa int64, propio alcance) (any, error) {
	id, err := idRuta(r)
	if err != nil {
		return nil, err
	}
	k, err := leerTicket(s.db.QueryRowContext(r.Context(), consultaTicket+"WHERE k.id_ticket = ? AND k.fk_idempresa = ?", id, empresa))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fallo(http.StatusNotFound, fmt.Sprintf("No encontramos el ticket #%d en tu empresa.", id))
	}
	if err != nil {
		return nil, err
	}
	if err := s.db.QueryRowContext(r.Context(), "SELECT EXISTS(SELECT 1 FROM ticket k WHERE k.id_ticket = ? AND "+propio.donde+")",
		append([]any{id}, propio.args...)...).Scan(&k.Gestiona); err != nil {
		return nil, err
	}
	filas, err := s.db.QueryContext(r.Context(), `SELECT h.estado, h.actor, CONCAT(t.nombre, ' ', t.apellidos), h.fecha
		FROM ticket_historial h LEFT JOIN tecnico t ON t.id_tecnico = h.tecnicofk WHERE h.ticketfk = ? ORDER BY h.id`, id)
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
	return k, filas.Err()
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
	propio := alcanceAdministrador(e)
	if e.Puesto != puestoAdministrador {
		propio.donde = "FALSE AND " + propio.donde // Cobrador y dueño solo consultan.
	}
	return s.detalle(r, e.Empresa, propio)
}

func (s *servidor) detalleTecnico(_ http.ResponseWriter, r *http.Request, t tecnico) (any, error) {
	return s.detalle(r, t.Empresa, alcanceTecnico(t))
}

func (s *servidor) tiposFallo(_ http.ResponseWriter, r *http.Request, _ empleado) (any, error) {
	filas, err := s.db.QueryContext(r.Context(), `SELECT id_tipo_fallo, descripcion FROM tipo_fallo WHERE activo = 1 ORDER BY id_tipo_fallo`)
	if err != nil {
		return nil, err
	}
	defer filas.Close()
	lista := []colonia{}
	for filas.Next() {
		var f colonia // Misma forma: id y nombre.
		if err := filas.Scan(&f.ID, &f.Nombre); err != nil {
			return nil, err
		}
		lista = append(lista, f)
	}
	return lista, filas.Err()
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
	filas, err := s.db.QueryContext(r.Context(), `SELECT k.id_ticket, k.estado, f.descripcion, k.fecha_creacion
		FROM ticket k JOIN usuario u ON u.id_usuario = k.usuariofk JOIN tipo_fallo f ON f.id_tipo_fallo = k.tipo_fallofk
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
	ahora := s.ahora()
	var id int64
	err := s.transaccion(r.Context(), func(tx *sql.Tx) error {
		res, err := tx.ExecContext(r.Context(), `INSERT INTO ticket
				(usuariofk, coloniafk, fk_idempresa, tipo_fallofk, telefono_contacto, descripcion, estado, creado_por, fecha_creacion)
			SELECT u.id_usuario, u.coloniafk, u.fk_idempresa, f.id_tipo_fallo, ?, ?, 'PENDIENTE', ?, ?
			FROM usuario u JOIN tipo_fallo f ON f.id_tipo_fallo = ? AND f.activo = 1 WHERE `+condicionCliente(e),
			telefono, textoOpcional(d.Descripcion), e.ID, ahora, d.IdTipoFallo, d.IdUsuario, e.Empresa, e.ID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fallo(http.StatusBadRequest, "Elige un tipo de fallo y un cliente de tus colonias.")
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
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
	return map[string]any{"id": id, "creado": ahora}, err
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
		a := alcanceAdministrador(e)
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
	return s.avanzar(r, t, "ASIGNADO", "TOMADO", "fecha_tomado", nil)
}

func (s *servidor) atenderReporte(_ http.ResponseWriter, r *http.Request, t tecnico) (any, error) {
	return s.avanzar(r, t, "TOMADO", "ATENDIENDO", "fecha_atendiendo", nil)
}

func (s *servidor) cerrarReporte(w http.ResponseWriter, r *http.Request, t tecnico) (any, error) {
	var d struct{ Solucion string }
	if err := leer(w, r, &d); err != nil {
		return nil, err
	}
	d.Solucion = strings.TrimSpace(d.Solucion)
	if n := utf8.RuneCountInString(d.Solucion); n < 10 || n > 2000 {
		return nil, fallo(http.StatusBadRequest, "Describe qué hiciste para resolverlo (mínimo 10 caracteres).")
	}
	return s.avanzar(r, t, "ATENDIENDO", "CERRADO", "fecha_cierre", d.Solucion)
}

// avanzar mueve el ticket un paso. La condición del estado anterior evita saltos y dobles clics.
func (s *servidor) avanzar(r *http.Request, t tecnico, desde, hasta, columna string, solucion any) (any, error) {
	id, err := idRuta(r)
	if err != nil {
		return nil, err
	}
	ahora := s.ahora()
	return s.ok(s.transaccion(r.Context(), func(tx *sql.Tx) error {
		res, err := tx.ExecContext(r.Context(), fmt.Sprintf(`UPDATE ticket SET estado = ?, %s = ?, solucion = COALESCE(?, solucion)
			WHERE id_ticket = ? AND tecnicofk = ? AND estado = ?`, columna), hasta, ahora, solucion, id, t.ID, desde)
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
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := f(tx); err != nil {
		return err
	}
	return tx.Commit()
}
