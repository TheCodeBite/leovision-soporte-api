package main

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Una orden puede necesitar más de una visita. Dos casos distintos:
//   - Reagendar: no se pudo hacer el trabajo ese día. Es el mismo ticket con otra fecha.
//   - Dar seguimiento: ya se había cerrado y el cliente volvió a fallar. Es un ticket nuevo que nace del anterior.

var motivosReagenda = []string{"El cliente no estaba", "El cliente pidió otro día", "No dieron acceso al domicilio", "Clima", "Falta material o equipo", "Falla general en la zona", "Otro"}

// visita es un intento que no se completó y se movió de día.
type visita struct {
	Tecnico *string   `json:"tecnico"`
	Llego   bool      `json:"llego"` // Ya estaba en el domicilio. Si no, solo se cambió la fecha.
	Motivo  string    `json:"motivo"`
	Nota    *string   `json:"nota"`
	Dia     string    `json:"dia"`
	Horario *string   `json:"horario"`
	Actor   string    `json:"actor"`
	Fecha   time.Time `json:"fecha"`
}

// nodo es un ticket dentro del árbol de una orden.
type nodo struct {
	ID       int64      `json:"id"`
	Padre    *int64     `json:"padre"`
	Estado   string     `json:"estado"`
	Fallo    string     `json:"fallo"`
	SinCosto bool       `json:"sinCosto"`
	Tecnico  *string    `json:"tecnico"`
	Dia      *string    `json:"programado"`
	Horario  *string    `json:"horario"`
	Solucion *string    `json:"solucion"`
	Creado   time.Time  `json:"creado"`
	Cerrado  *time.Time `json:"cerrado"`
	Visitas  []visita   `json:"visitas"`
}

// hilo sube hasta la orden original y baja por todos sus seguimientos.
func (s *servidor) hilo(ctx context.Context, id int64) ([]nodo, error) {
	filas, err := s.db.QueryContext(ctx, `WITH RECURSIVE sube AS (
			SELECT id_ticket, ticket_padrefk FROM ticket WHERE id_ticket = ?
			UNION ALL SELECT p.id_ticket, p.ticket_padrefk FROM ticket p JOIN sube ON p.id_ticket = sube.ticket_padrefk
		), baja AS (
			SELECT id_ticket FROM sube WHERE ticket_padrefk IS NULL
			UNION ALL SELECT h.id_ticket FROM ticket h JOIN baja ON h.ticket_padrefk = baja.id_ticket
		)
		SELECT k.id_ticket, k.ticket_padrefk, k.estado, `+textoFallo+`, k.sin_costo, CONCAT(t.nombre, ' ', t.apellidos), DATE_FORMAT(k.fecha_programada, '%Y-%m-%d'), k.horario_programado,
			k.solucion, k.fecha_creacion, k.fecha_cierre
		FROM baja JOIN ticket k ON k.id_ticket = baja.id_ticket LEFT JOIN tipo_fallo f ON f.id_tipo_fallo = k.tipo_fallofk LEFT JOIN tecnico t ON t.id_tecnico = k.tecnicofk
		ORDER BY k.id_ticket`, id)
	if err != nil {
		return nil, err
	}
	defer filas.Close()
	lista, ids := []nodo{}, []any{}
	for filas.Next() {
		n := nodo{Visitas: []visita{}}
		if err := filas.Scan(&n.ID, &n.Padre, &n.Estado, &n.Fallo, &n.SinCosto, &n.Tecnico, &n.Dia, &n.Horario, &n.Solucion, &n.Creado, &n.Cerrado); err != nil {
			return nil, err
		}
		lista, ids = append(lista, n), append(ids, n.ID)
	}
	if err := filas.Err(); err != nil || len(lista) == 0 {
		return lista, err
	}
	vs, err := s.db.QueryContext(ctx, `SELECT r.ticketfk, CONCAT(t.nombre, ' ', t.apellidos), r.estado_anterior = 'ATENDIENDO', r.motivo, r.nota, DATE_FORMAT(r.fecha_nueva, '%Y-%m-%d'), r.horario_nuevo, r.actor, r.fecha
		FROM ticket_reagenda r LEFT JOIN tecnico t ON t.id_tecnico = r.tecnicofk WHERE r.ticketfk IN (`+signos(len(ids))+`) ORDER BY r.id`, ids...)
	if err != nil {
		return nil, err
	}
	defer vs.Close()
	for vs.Next() {
		var k int64
		var v visita
		if err := vs.Scan(&k, &v.Tecnico, &v.Llego, &v.Motivo, &v.Nota, &v.Dia, &v.Horario, &v.Actor, &v.Fecha); err != nil {
			return nil, err
		}
		i := slices.IndexFunc(lista, func(n nodo) bool { return n.ID == k })
		lista[i].Visitas = append(lista[i].Visitas, v)
	}
	return lista, vs.Err()
}

func (s *servidor) reagendarPersonal(w http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	return s.reagendar(w, r, e.Nombre, alcanceGestion(e))
}

func (s *servidor) reagendarTecnico(w http.ResponseWriter, r *http.Request, t tecnico) (any, error) {
	return s.reagendar(w, r, t.Nombre, alcanceTecnico(t))
}

// reagendar mueve la orden a otro día. Conserva al técnico, que la vuelve a tomar cuando le toque.
func (s *servidor) reagendar(w http.ResponseWriter, r *http.Request, actor string, suyo alcance) (any, error) {
	id, err := idRuta(r)
	if err != nil {
		return nil, err
	}
	var d struct{ Motivo, Nota, Fecha, Horario string }
	if err := leer(w, r, &d); err != nil {
		return nil, err
	}
	d.Nota = strings.TrimSpace(d.Nota)
	ahora := s.ahora()
	hoy := ahora.Format("2006-01-02")
	dia, err := s.fecha(d.Fecha, "fecha de la nueva visita")
	switch {
	case err != nil:
		return nil, err
	case !slices.Contains(motivosReagenda, d.Motivo):
		return nil, fallo(http.StatusBadRequest, "Elige por qué se reagenda.")
	case d.Motivo == "Otro" && largo(d.Nota) < 5:
		return nil, fallo(http.StatusBadRequest, "Explica el motivo en la nota.")
	case largo(d.Nota) > 500:
		return nil, fallo(http.StatusBadRequest, "La nota no puede pasar de 500 letras.")
	case d.Horario != "" && d.Horario != "MANANA" && d.Horario != "TARDE":
		return nil, fallo(http.StatusBadRequest, "El horario no es válido.")
	case dia.Format("2006-01-02") < hoy:
		return nil, fallo(http.StatusBadRequest, "La nueva visita debe ser hoy o después.")
	case dia.After(ahora.AddDate(1, 0, 0)):
		return nil, fallo(http.StatusBadRequest, "Elige una fecha dentro del próximo año.")
	}
	ctx := r.Context()
	return s.ok(s.transaccion(ctx, func(tx *sql.Tx) error {
		var estado string
		var tec sql.NullInt64
		err := tx.QueryRowContext(ctx, `SELECT k.estado, k.tecnicofk FROM ticket k WHERE k.id_ticket = ? AND `+suyo.donde+` FOR UPDATE`, append([]any{id}, suyo.args...)...).Scan(&estado, &tec)
		if errors.Is(err, sql.ErrNoRows) {
			return fallo(http.StatusConflict, "Este reporte ya no está a tu cargo. Actualiza la lista.")
		}
		if err != nil {
			return err
		}
		if estado == "CERRADO" {
			return fallo(http.StatusConflict, "Ese reporte ya está cerrado. Si el fallo volvió, dale seguimiento.")
		}
		nuevo := "PENDIENTE"
		if tec.Valid {
			nuevo = "ASIGNADO"
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO ticket_reagenda (ticketfk, tecnicofk, estado_anterior, motivo, nota, fecha_nueva, horario_nuevo, actor, fecha) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			id, tec, estado, d.Motivo, textoOpcional(d.Nota), d.Fecha, textoOpcional(d.Horario), actor, ahora); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE ticket SET estado = ?, fecha_programada = ?, horario_programado = ?, fecha_tomado = NULL, fecha_atendiendo = NULL WHERE id_ticket = ?`,
			nuevo, d.Fecha, textoOpcional(d.Horario), id); err != nil {
			return err
		}
		return anotar(ctx, tx, id, "REAGENDADO", actor, tec, ahora)
	}))
}

// revisarPadre: solo se da seguimiento a un ticket cerrado del mismo cliente, y uno a la vez.
func revisarPadre(ctx context.Context, tx *sql.Tx, e empleado, padre, cliente int64) error {
	if padre == 0 {
		return nil
	}
	var estado string
	err := tx.QueryRowContext(ctx, `SELECT estado FROM ticket WHERE id_ticket = ? AND usuariofk = ? AND fk_idempresa = ? FOR UPDATE`, padre, cliente, e.Empresa).Scan(&estado)
	if errors.Is(err, sql.ErrNoRows) {
		return fallo(http.StatusBadRequest, "Ese ticket no es de este cliente.")
	}
	if err != nil {
		return err
	}
	if estado != "CERRADO" {
		return fallo(http.StatusConflict, "Ese ticket sigue abierto. Reagéndalo en lugar de levantar otro.")
	}
	var abierto sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT MIN(id_ticket) FROM ticket WHERE ticket_padrefk = ? AND estado <> 'CERRADO'`, padre).Scan(&abierto); err != nil {
		return err
	}
	if abierto.Valid {
		return fallo(http.StatusConflict, "Ya hay un seguimiento abierto de ese ticket: el #"+strconv.FormatInt(abierto.Int64, 10)+".")
	}
	return nil
}

// previsto es un cargo que ya trae la orden antes de que el técnico la cierre.
type previsto struct {
	ID            int64   `json:"id"`
	Nombre        string  `json:"nombre"`
	Precio        *dinero `json:"precio"` // null: la empresa no lo ha configurado.
	Cantidad      int     `json:"cantidad"`
	Observaciones *string `json:"observaciones"`
	Fijo          bool    `json:"fijo"`   // El técnico no lo puede quitar.
	Pagado        bool    `json:"pagado"` // Se cobró al levantar la orden: conserva ese precio.
}

type consultor interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// previstos junta lo que se reportó con lo que ya se había cobrado. Lo cobrado conserva el precio de ese día;
// si ese pago se canceló, vuelve a ser un trabajo como los demás.
func previstos(ctx context.Context, q consultor, idTicket, empresa int64) ([]previsto, error) {
	filas, err := q.QueryContext(ctx, `SELECT f.id_tipo_fallo, COALESCE(d.concepto, f.descripcion), COALESCE(d.precio_unitario, v.precio), COALESCE(d.cantidad, 1), d.observaciones, COALESCE(v.fijo, 0), d.id IS NOT NULL
		FROM (SELECT i.tipo_fallofk, MIN(i.id) AS lugar FROM ticket_incidencia i WHERE i.ticketfk = ? AND i.etapa = 'REPORTADA' GROUP BY i.tipo_fallofk
			UNION SELECT x.tipo_fallofk, 0 FROM cargo g JOIN cargo_detalle x ON x.cargofk = g.id_cargo WHERE g.ticketfk = ? AND g.pagado > 0 AND x.tipo_fallofk IS NOT NULL
				AND NOT EXISTS (SELECT 1 FROM ticket_incidencia i WHERE i.ticketfk = g.ticketfk AND i.etapa = 'REPORTADA' AND i.tipo_fallofk = x.tipo_fallofk)) z
		JOIN tipo_fallo f ON f.id_tipo_fallo = z.tipo_fallofk
		LEFT JOIN precio_servicio v ON v.tipo_fallofk = f.id_tipo_fallo AND v.fk_idempresa = ?
		LEFT JOIN cargo g ON g.ticketfk = ? AND g.pagado > 0 LEFT JOIN cargo_detalle d ON d.cargofk = g.id_cargo AND d.tipo_fallofk = f.id_tipo_fallo
		ORDER BY z.lugar, f.id_tipo_fallo`, idTicket, idTicket, empresa, idTicket)
	if err != nil {
		return nil, err
	}
	defer filas.Close()
	lista := []previsto{}
	for filas.Next() {
		var p previsto
		if err := filas.Scan(&p.ID, &p.Nombre, &p.Precio, &p.Cantidad, &p.Observaciones, &p.Fijo, &p.Pagado); err != nil {
			return nil, err
		}
		lista = append(lista, p)
	}
	return lista, filas.Err()
}

func fijosReportados(ctx context.Context, q consultor, idTicket, empresa int64) ([]previsto, error) {
	lista, err := previstos(ctx, q, idTicket, empresa)
	return slices.DeleteFunc(lista, func(p previsto) bool { return !p.Fijo }), err
}

func sinPrecio(nombre string) error {
	return fallo(http.StatusConflict, "“"+nombre+"” todavía no tiene precio. El administrador lo configura en Cargos adicionales.")
}

var errRepetido = fallo(http.StatusConflict, "Esa operación ya se usó para otra orden. Cierra la ventana y vuelve a intentar.")

// cobrarOrden recibe un pago antes de la visita. Registra el cargo con lo reportado; lo que se agregue después se suma al cerrar.
func cobrarOrden(ctx context.Context, tx *sql.Tx, a actor, idTicket int64, c cobro, ahora time.Time) (int64, error) {
	var idCargo int64
	err := tx.QueryRowContext(ctx, `SELECT id_cargo FROM cargo WHERE ticketfk = ?`, idTicket).Scan(&idCargo)
	if errors.Is(err, sql.ErrNoRows) {
		lista, err := previstos(ctx, tx, idTicket, a.Empresa)
		if err != nil {
			return 0, err
		}
		if len(lista) == 0 {
			return 0, fallo(http.StatusConflict, "Primero elige qué se va a hacer, para saber cuánto cobrar.")
		}
		var subtotal dinero
		renglones := []renglon{}
		for _, p := range lista {
			if p.Precio == nil {
				return 0, sinPrecio(p.Nombre)
			}
			subtotal += *p.Precio
			renglones = append(renglones, renglon{Concepto: p.Nombre, Cantidad: 1, Precio: *p.Precio, Subtotal: *p.Precio, idFallo: p.ID})
		}
		if subtotal == 0 {
			return 0, fallo(http.StatusConflict, "Lo que se reportó no tiene costo. No hay nada que cobrar.")
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO cargo (categoria, fk_idempresa, usuariofk, ticketfk, creado_por, creado_tecnicofk, subtotal, total, fecha_creacion)
			SELECT 'TECNICO', k.fk_idempresa, k.usuariofk, k.id_ticket, ?, ?, ?, ?, ? FROM ticket k WHERE k.id_ticket = ?`, a.Empleado, a.Tecnico, subtotal, subtotal, ahora, idTicket)
		if err != nil {
			return 0, err
		}
		if idCargo, err = res.LastInsertId(); err != nil {
			return 0, err
		}
		if err := guardarRenglones(ctx, tx, idCargo, renglones); err != nil {
			return 0, err
		}
		if err := auditar(ctx, tx, a, "cargo", idCargo, "crear", map[string]any{"ticket": idTicket, "subtotal": subtotal, "total": subtotal, "antesDeLaVisita": true}, ahora); err != nil {
			return 0, err
		}
	} else if err != nil {
		return 0, err
	}
	id, err := cobrar(ctx, tx, a, c, servicioTec, idCargo, ahora, `g.id_cargo = ?`, idCargo)
	if err != nil {
		return 0, err
	}
	// "cobrar" responde con el pago anterior si la clave ya se usó. Si ese pago fue de otra orden, esta petición es una repetición.
	var deEsta bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pago_adicional_cargo WHERE pagofk = ? AND cargofk = ?)`, id, idCargo).Scan(&deEsta); err != nil {
		return 0, err
	} else if !deEsta {
		return 0, errRepetido
	}
	return id, nil
}

// pagarReporte: el cliente pasa a pagar después de levantar la orden y antes de que vaya el técnico.
func (s *servidor) pagarReporte(w http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	id, err := idRuta(r)
	if err != nil {
		return nil, err
	}
	var d cobro
	if err := leer(w, r, &d); err != nil {
		return nil, err
	}
	var idPago int64
	err = s.transaccion(r.Context(), func(tx *sql.Tx) error {
		var cliente, levanto int64
		var estado string
		var gratis bool
		err := tx.QueryRowContext(r.Context(), `SELECT usuariofk, creado_por, estado, sin_costo FROM ticket WHERE id_ticket = ? AND fk_idempresa = ? FOR UPDATE`, id, e.Empresa).Scan(&cliente, &levanto, &estado, &gratis)
		if errors.Is(err, sql.ErrNoRows) {
			return fallo(http.StatusNotFound, "No encontramos ese reporte.")
		}
		if err != nil {
			return err
		}
		if levanto != e.ID {
			if ok, err := clienteAlcanzable(r.Context(), tx, e, cliente); err != nil || !ok {
				return mezclar(err, errSinPermisoCobro)
			}
		}
		if estado == "CERRADO" {
			return fallo(http.StatusConflict, "Ese reporte ya se cerró. Actualiza para ver cuánto debe.")
		}
		if gratis {
			return fallo(http.StatusConflict, "Es un seguimiento sin costo. Si hay algo que cobrar, se agrega al cerrarlo.")
		}
		idPago, err = cobrarOrden(r.Context(), tx, e.actor(), id, d, s.ahora())
		return err
	})
	return map[string]int64{"idPago": idPago}, err
}

// cambiarFallos corrige lo reportado mientras la orden sigue abierta. Es la forma de quitar un cargo fijo: administrador o dueño.
func (s *servidor) cambiarFallos(w http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	id, err := idRuta(r)
	if err != nil {
		return nil, err
	}
	var d struct {
		IdsFallo       []int64
		DesconoceFallo bool
	}
	if err := leer(w, r, &d); err != nil {
		return nil, err
	}
	fallos := unicos(d.IdsFallo)
	switch {
	case (len(fallos) == 0) != d.DesconoceFallo:
		return nil, fallo(http.StatusBadRequest, "Elige qué falla, o marca que el cliente no sabe la causa.")
	case len(fallos) > 8:
		return nil, fallo(http.StatusBadRequest, "Elige como máximo 8 fallas.")
	}
	ctx, ahora := r.Context(), s.ahora()
	return s.ok(s.transaccion(ctx, func(tx *sql.Tx) error {
		a := alcanceGestion(e)
		var estado string
		err := tx.QueryRowContext(ctx, `SELECT k.estado FROM ticket k WHERE k.id_ticket = ? AND `+a.donde+` FOR UPDATE`, append([]any{id}, a.args...)...).Scan(&estado)
		if errors.Is(err, sql.ErrNoRows) {
			return fallo(http.StatusNotFound, "No encontramos ese reporte.")
		}
		if err != nil {
			return err
		}
		if estado == "CERRADO" {
			return fallo(http.StatusConflict, "Ese reporte ya está cerrado.")
		}
		antes, err := previstos(ctx, tx, id, e.Empresa)
		if err != nil {
			return err
		}
		nombres := []string{}
		for _, p := range antes {
			nombres = append(nombres, p.Nombre)
			if p.Pagado && !slices.Contains(fallos, p.ID) {
				return fallo(http.StatusConflict, "“"+p.Nombre+"” ya se cobró. Para quitarlo, primero cancela ese pago.")
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM ticket_incidencia WHERE ticketfk = ? AND etapa = 'REPORTADA'`, id); err != nil {
			return err
		}
		if err := anotarFallos(ctx, tx, id, "REPORTADA", fallos); err != nil {
			return err
		}
		var primero any
		if len(fallos) > 0 {
			primero = fallos[0]
		}
		if _, err := tx.ExecContext(ctx, `UPDATE ticket SET tipo_fallofk = ? WHERE id_ticket = ?`, primero, id); err != nil {
			return err
		}
		return auditar(ctx, tx, e.actor(), "ticket", id, "cambiar_fallas", map[string]any{"antes": nombres, "ahora": fallos}, ahora)
	}))
}
