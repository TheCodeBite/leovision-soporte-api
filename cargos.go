package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Los cargos son lo que un cliente debe además de su mensualidad: su instalación o una reparación.
// Las mensualidades siguen en "pagos", a cargo de leovisionTV-API.

const (
	instalacion = "INSTALACION"
	servicioTec = "TECNICO"
	mensualidad = "MENSUALIDAD"
)

// actor es quien hace la operación: un empleado o un técnico.
type actor struct {
	Empresa           int64
	Nombre            string
	Empleado, Tecnico any  // Uno trae el id y el otro es nil.
	Autoriza          bool // Puede dar descuentos: administrador y dueño.
	Cobra             bool
}

func (e empleado) actor() actor {
	return actor{Empresa: e.Empresa, Nombre: e.Nombre, Empleado: e.ID, Autoriza: e.Puesto != puestoCobrador, Cobra: true}
}

func (t tecnico) actor() actor {
	return actor{Empresa: t.Empresa, Nombre: t.Nombre, Tecnico: t.ID, Cobra: t.Cobra}
}

func auditar(ctx context.Context, tx *sql.Tx, a actor, entidad string, id int64, accion string, detalle map[string]any, ahora time.Time) error {
	j, err := json.Marshal(detalle)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO auditoria_financiera (fk_idempresa, entidad, entidad_id, accion, detalle, actor, clientefk, tecnicofk, fecha)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, a.Empresa, entidad, id, accion, string(j), a.Nombre, a.Empleado, a.Tecnico, ahora)
	return err
}

func motivoValido(m *string) bool {
	*m = strings.TrimSpace(*m)
	return largo(*m) >= 3 && largo(*m) <= 255
}

// ---- Catálogo de instalaciones y precios por empresa ----

type conceptoInstalacion struct {
	ID          int64     `json:"id"`
	Nombre      string    `json:"nombre"`
	Descripcion *string   `json:"descripcion"`
	Precio      dinero    `json:"precio"`
	Fijo        bool      `json:"fijo"` // El técnico no lo cambia por otro al dar de alta.
	Activo      bool      `json:"activo"`
	Creado      time.Time `json:"creado"`
	Actualizado time.Time `json:"actualizado"`
	Actualizo   string    `json:"actualizo"`
}

func (s *servidor) listarInstalaciones(_ http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	return s.conceptosInstalacion(r.Context(), e.Empresa, false)
}

func (s *servidor) conceptosInstalacion(ctx context.Context, empresa int64, soloActivos bool) ([]conceptoInstalacion, error) {
	filas, err := s.db.QueryContext(ctx, `SELECT i.id_cargo_instalacion, i.nombre, i.descripcion, i.precio, i.fijo, i.activo, i.fecha_creacion, i.fecha_actualizacion,
			CONCAT(p.nombre, ' ', p.apellidos)
		FROM cargo_instalacion i JOIN cliente p ON p.id = i.actualizado_por
		WHERE i.fk_idempresa = ? AND (i.activo = 1 OR ? = FALSE) ORDER BY i.activo DESC, i.nombre`, empresa, soloActivos)
	if err != nil {
		return nil, err
	}
	defer filas.Close()
	lista := []conceptoInstalacion{}
	for filas.Next() {
		var c conceptoInstalacion
		if err := filas.Scan(&c.ID, &c.Nombre, &c.Descripcion, &c.Precio, &c.Fijo, &c.Activo, &c.Creado, &c.Actualizado, &c.Actualizo); err != nil {
			return nil, err
		}
		lista = append(lista, c)
	}
	return lista, filas.Err()
}

func (s *servidor) crearInstalacion(w http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	return s.guardarInstalacion(w, r, e, 0)
}

func (s *servidor) editarInstalacion(w http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	id, err := idRuta(r)
	if err != nil {
		return nil, err
	}
	return s.guardarInstalacion(w, r, e, id)
}

var errCargosBloqueados = fallo(http.StatusForbidden, "El dueño dejó este módulo solo de consulta para ti.")

func (s *servidor) guardarInstalacion(w http.ResponseWriter, r *http.Request, e empleado, id int64) (any, error) {
	if !e.EditaCargos {
		return nil, errCargosBloqueados
	}
	var d struct {
		Nombre, Descripcion string
		Precio              *dinero
		Fijo                *bool // Sin mandarlo se conserva; en uno nuevo queda fijo.
	}
	if err := leer(w, r, &d); err != nil {
		return nil, err
	}
	d.Nombre, d.Descripcion = strings.TrimSpace(d.Nombre), strings.TrimSpace(d.Descripcion)
	switch {
	case largo(d.Nombre) < 3 || largo(d.Nombre) > 120:
		return nil, fallo(http.StatusBadRequest, "El concepto debe tener entre 3 y 120 letras.")
	case largo(d.Descripcion) > 255:
		return nil, fallo(http.StatusBadRequest, "La descripción no puede pasar de 255 letras.")
	case d.Precio == nil:
		return nil, fallo(http.StatusBadRequest, "Escribe el precio. Si no se cobra, escribe 0.")
	case *d.Precio < 0 || *d.Precio > montoMaximo:
		return nil, fallo(http.StatusBadRequest, "El precio no es válido.")
	}
	ahora, ctx, a := s.ahora(), r.Context(), e.actor()
	err := s.transaccion(ctx, func(tx *sql.Tx) error {
		if id == 0 {
			res, err := tx.ExecContext(ctx, `INSERT INTO cargo_instalacion (fk_idempresa, nombre, descripcion, precio, fijo, creado_por, actualizado_por, fecha_creacion, fecha_actualizacion)
				VALUES (?, ?, ?, ?, COALESCE(?, 1), ?, ?, ?, ?)`, e.Empresa, d.Nombre, textoOpcional(d.Descripcion), *d.Precio, d.Fijo, e.ID, e.ID, ahora, ahora)
			if err != nil {
				return err
			}
			if id, err = res.LastInsertId(); err != nil {
				return err
			}
			return auditar(ctx, tx, a, "instalacion", id, "crear", map[string]any{"nombre": d.Nombre, "precio": *d.Precio, "fijo": d.Fijo}, ahora)
		}
		var nombre string
		var precio dinero
		var fijo bool
		err := tx.QueryRowContext(ctx, `SELECT nombre, precio, fijo FROM cargo_instalacion WHERE id_cargo_instalacion = ? AND fk_idempresa = ? FOR UPDATE`, id, e.Empresa).Scan(&nombre, &precio, &fijo)
		if errors.Is(err, sql.ErrNoRows) {
			return errSinConcepto
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE cargo_instalacion SET nombre = ?, descripcion = ?, precio = ?, fijo = COALESCE(?, fijo), actualizado_por = ?, fecha_actualizacion = ? WHERE id_cargo_instalacion = ?`,
			d.Nombre, textoOpcional(d.Descripcion), *d.Precio, d.Fijo, e.ID, ahora, id); err != nil {
			return err
		}
		return auditar(ctx, tx, a, "instalacion", id, "editar", map[string]any{"antes": map[string]any{"nombre": nombre, "precio": precio, "fijo": fijo}, "nombre": d.Nombre, "precio": *d.Precio, "fijo": d.Fijo}, ahora)
	})
	if duplicado(err) {
		return nil, fallo(http.StatusConflict, "Ya tienes un concepto con ese nombre.")
	}
	return map[string]int64{"id": id}, err
}

var errSinConcepto = fallo(http.StatusNotFound, "No encontramos ese concepto.")

func (s *servidor) estadoInstalacion(w http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	if !e.EditaCargos {
		return nil, errCargosBloqueados
	}
	id, activo, err := leerEstado(w, r)
	if err != nil {
		return nil, err
	}
	ahora := s.ahora()
	return s.ok(s.transaccion(r.Context(), func(tx *sql.Tx) error {
		res, err := tx.ExecContext(r.Context(), `UPDATE cargo_instalacion SET activo = ?, actualizado_por = ?, fecha_actualizacion = ? WHERE id_cargo_instalacion = ? AND fk_idempresa = ?`,
			activo, e.ID, ahora, id, e.Empresa)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return errSinConcepto
		}
		return auditar(r.Context(), tx, e.actor(), "instalacion", id, "estado", map[string]any{"activo": activo}, ahora)
	}))
}

// servicio es un concepto del catálogo global con el precio de una empresa.
type servicio struct {
	ID          int64      `json:"id"`
	Nombre      string     `json:"nombre"`
	Precio      *dinero    `json:"precio"` // null: sin configurar. 0: gratuito.
	Fijo        bool       `json:"fijo"`   // El técnico no lo puede quitar de la orden.
	Actualizado *time.Time `json:"actualizado"`
	Actualizo   *string    `json:"actualizo"`
}

func (s *servidor) servicios(ctx context.Context, empresa int64) ([]servicio, error) {
	filas, err := s.db.QueryContext(ctx, `SELECT f.id_tipo_fallo, f.descripcion, v.precio, COALESCE(v.fijo, 0), v.fecha_actualizacion, CONCAT(p.nombre, ' ', p.apellidos)
		FROM tipo_fallo f LEFT JOIN precio_servicio v ON v.tipo_fallofk = f.id_tipo_fallo AND v.fk_idempresa = ?
		LEFT JOIN cliente p ON p.id = v.actualizado_por WHERE f.activo = 1 ORDER BY f.descripcion`, empresa)
	if err != nil {
		return nil, err
	}
	defer filas.Close()
	lista := []servicio{}
	for filas.Next() {
		var v servicio
		if err := filas.Scan(&v.ID, &v.Nombre, &v.Precio, &v.Fijo, &v.Actualizado, &v.Actualizo); err != nil {
			return nil, err
		}
		lista = append(lista, v)
	}
	return lista, filas.Err()
}

func (s *servidor) preciosServicio(_ http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	return s.servicios(r.Context(), e.Empresa)
}

func (s *servidor) guardarPrecio(w http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	if !e.EditaCargos {
		return nil, errCargosBloqueados
	}
	id, err := idRuta(r)
	if err != nil {
		return nil, err
	}
	var d struct {
		Precio *dinero
		Fijo   *bool // Sin mandarlo se conserva.
	}
	if err := leer(w, r, &d); err != nil {
		return nil, err
	}
	if d.Precio != nil && (*d.Precio < 0 || *d.Precio > montoMaximo) {
		return nil, fallo(http.StatusBadRequest, "El precio no es válido.")
	}
	ahora, ctx := s.ahora(), r.Context()
	return s.ok(s.transaccion(ctx, func(tx *sql.Tx) error {
		var antes *dinero
		var fijo bool
		err := tx.QueryRowContext(ctx, `SELECT v.precio, COALESCE(v.fijo, 0) FROM tipo_fallo f LEFT JOIN precio_servicio v ON v.tipo_fallofk = f.id_tipo_fallo AND v.fk_idempresa = ?
			WHERE f.id_tipo_fallo = ? AND f.activo = 1`, e.Empresa, id).Scan(&antes, &fijo)
		if errors.Is(err, sql.ErrNoRows) {
			return errSinConcepto
		}
		if err != nil {
			return err
		}
		queda := fijo
		if d.Fijo != nil {
			queda = *d.Fijo
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO precio_servicio (fk_idempresa, tipo_fallofk, precio, fijo, actualizado_por, fecha_creacion, fecha_actualizacion) VALUES (?, ?, ?, ?, ?, ?, ?)
			ON DUPLICATE KEY UPDATE precio = VALUES(precio), fijo = VALUES(fijo), actualizado_por = VALUES(actualizado_por), fecha_actualizacion = VALUES(fecha_actualizacion)`,
			e.Empresa, id, d.Precio, queda, e.ID, ahora, ahora); err != nil {
			return err
		}
		return auditar(ctx, tx, e.actor(), "precio_servicio", id, "precio", map[string]any{"antes": antes, "precio": d.Precio, "eraFijo": fijo, "fijo": queda}, ahora)
	}))
}

func (s *servidor) metodosPago(ctx context.Context) ([]colonia, error) {
	return s.opciones(ctx, `SELECT id_metodo_pago, nombre_metodo_pago FROM metodo_pago ORDER BY id_metodo_pago`)
}

// ---- Cargos ----

type renglon struct {
	Concepto      string  `json:"concepto"`
	Cantidad      int     `json:"cantidad"`
	Precio        dinero  `json:"precio"`
	Subtotal      dinero  `json:"subtotal"`
	Observaciones *string `json:"observaciones"`
	idFallo       any
	idInstalacion any
}

type cargo struct {
	ID              int64      `json:"id"`
	Categoria       string     `json:"categoria"`
	IDTicket        *int64     `json:"idTicket"`
	IDContrato      *int64     `json:"idContrato"`
	Tecnico         *string    `json:"tecnico"`
	Registro        string     `json:"registro"`
	Subtotal        dinero     `json:"subtotal"`
	Descuento       dinero     `json:"descuento"`
	DescuentoMotivo *string    `json:"descuentoMotivo"`
	DescuentoDio    *string    `json:"descuentoAutorizo"`
	EsGarantia      bool       `json:"esGarantia"`
	Garantia        dinero     `json:"garantia"`
	GarantiaMotivo  *string    `json:"garantiaMotivo"`
	GarantiaDio     *string    `json:"garantiaAplico"`
	Total           dinero     `json:"total"`
	Pagado          dinero     `json:"pagado"`
	Saldo           dinero     `json:"saldo"`
	Estado          string     `json:"estado"`
	Creado          time.Time  `json:"creado"`
	Cancelado       *time.Time `json:"cancelado"`
	CanceladoMotivo *string    `json:"canceladoMotivo"`
	Detalle         []renglon  `json:"detalle"`
	Pagos           []pago     `json:"pagos,omitempty"`
}

const consultaCargo = `SELECT g.id_cargo, g.categoria, g.ticketfk, g.solicitudfk, CONCAT(gt.nombre, ' ', gt.apellidos),
		COALESCE(CONCAT(gp.nombre, ' ', gp.apellidos), CONCAT(gr.nombre, ' ', gr.apellidos)), g.subtotal, g.descuento, g.descuento_motivo, g.descuento_autorizo,
		g.es_garantia, g.garantia_monto, g.garantia_motivo, g.garantia_aplico, g.total, g.pagado, g.saldo, g.estado, g.fecha_creacion, g.fecha_cancelacion, g.motivo_cancelacion
	FROM cargo g LEFT JOIN tecnico gt ON gt.id_tecnico = g.tecnicofk LEFT JOIN cliente gp ON gp.id = g.creado_por LEFT JOIN tecnico gr ON gr.id_tecnico = g.creado_tecnicofk `

// buscarCargos trae los cargos con su desglose.
func (s *servidor) buscarCargos(ctx context.Context, donde string, args ...any) ([]*cargo, error) {
	filas, err := s.db.QueryContext(ctx, consultaCargo+donde, args...)
	if err != nil {
		return nil, err
	}
	defer filas.Close()
	lista, porID, ids := []*cargo{}, map[int64]*cargo{}, []any{}
	for filas.Next() {
		g := &cargo{Detalle: []renglon{}}
		if err := filas.Scan(&g.ID, &g.Categoria, &g.IDTicket, &g.IDContrato, &g.Tecnico, &g.Registro, &g.Subtotal, &g.Descuento, &g.DescuentoMotivo, &g.DescuentoDio,
			&g.EsGarantia, &g.Garantia, &g.GarantiaMotivo, &g.GarantiaDio, &g.Total, &g.Pagado, &g.Saldo, &g.Estado, &g.Creado, &g.Cancelado, &g.CanceladoMotivo); err != nil {
			return nil, err
		}
		lista, ids, porID[g.ID] = append(lista, g), append(ids, g.ID), g
	}
	if err := filas.Err(); err != nil || len(lista) == 0 {
		return lista, err
	}
	det, err := s.db.QueryContext(ctx, `SELECT cargofk, concepto, cantidad, precio_unitario, subtotal, observaciones FROM cargo_detalle WHERE cargofk IN (`+signos(len(ids))+`) ORDER BY id`, ids...)
	if err != nil {
		return nil, err
	}
	defer det.Close()
	for det.Next() {
		var id int64
		var d renglon
		if err := det.Scan(&id, &d.Concepto, &d.Cantidad, &d.Precio, &d.Subtotal, &d.Observaciones); err != nil {
			return nil, err
		}
		porID[id].Detalle = append(porID[id].Detalle, d)
	}
	return lista, det.Err()
}

func signos(n int) string { return strings.TrimSuffix(strings.Repeat("?,", n), ",") }

// buscarCargo trae uno con sus pagos, o nil si no existe.
func (s *servidor) buscarCargo(ctx context.Context, donde string, args ...any) (*cargo, error) {
	lista, err := s.buscarCargos(ctx, donde, args...)
	if err != nil || len(lista) == 0 {
		return nil, err
	}
	g := lista[0]
	g.Pagos, err = s.buscarPagos(ctx, `JOIN pago_adicional_cargo z ON z.pagofk = p.id_pago WHERE z.cargofk = ? ORDER BY p.id_pago`, g.ID)
	return g, err
}

type descuento struct {
	Monto  dinero
	Motivo string
}

func (d *descuento) validar(a actor, subtotal dinero) error {
	switch {
	case d.Monto == 0:
		return nil
	case !a.Autoriza:
		return fallo(http.StatusForbidden, "Solo el administrador o el dueño autorizan descuentos.")
	case d.Monto < 0 || d.Monto > subtotal:
		return fallo(http.StatusBadRequest, "El descuento no puede ser mayor que "+subtotal.pesos()+".")
	case !motivoValido(&d.Motivo):
		return fallo(http.StatusBadRequest, "Escribe el motivo del descuento.")
	}
	return nil
}

// textoSi regresa el texto solo si aplica; si no, NULL.
func textoSi(aplica bool, t string) any {
	if !aplica {
		return nil
	}
	return t
}

func guardarRenglones(ctx context.Context, tx *sql.Tx, id int64, renglones []renglon) error {
	for _, d := range renglones {
		if _, err := tx.ExecContext(ctx, `INSERT INTO cargo_detalle (cargofk, tipo_fallofk, cargo_instalacionfk, concepto, cantidad, precio_unitario, subtotal, observaciones)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, id, d.idFallo, d.idInstalacion, d.Concepto, d.Cantidad, d.Precio, d.Subtotal, d.Observaciones); err != nil {
			return err
		}
	}
	return nil
}

// ponerInstalacion registra (o cambia, si todavía no hay pagos) el costo de instalación de un contrato.
// El precio sale del catálogo de la empresa; el que mande el navegador no cuenta.
func ponerInstalacion(ctx context.Context, tx *sql.Tx, a actor, idContrato, idConcepto int64, d descuento, ahora time.Time) (int64, error) {
	r := renglon{Cantidad: 1, idInstalacion: idConcepto}
	err := tx.QueryRowContext(ctx, `SELECT nombre, precio FROM cargo_instalacion WHERE id_cargo_instalacion = ? AND fk_idempresa = ? AND activo = 1`, idConcepto, a.Empresa).Scan(&r.Concepto, &r.Precio)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, fallo(http.StatusBadRequest, "Ese concepto de instalación ya no está disponible. Elige otro.")
	}
	if err != nil {
		return 0, err
	}
	r.Subtotal = r.Precio
	if err := d.validar(a, r.Subtotal); err != nil {
		return 0, err
	}
	con, total := d.Monto > 0, r.Subtotal-d.Monto
	detalle := map[string]any{"concepto": r.Concepto, "subtotal": r.Subtotal, "descuento": d.Monto, "motivoDescuento": d.Motivo, "total": total}

	var id int64
	var pagado dinero
	var fijo bool
	err = tx.QueryRowContext(ctx, `SELECT g.id_cargo, g.pagado, COALESCE((SELECT MAX(i.fijo) FROM cargo_detalle d JOIN cargo_instalacion i ON i.id_cargo_instalacion = d.cargo_instalacionfk WHERE d.cargofk = g.id_cargo), 1)
		FROM cargo g WHERE g.solicitudfk = ? FOR UPDATE`, idContrato).Scan(&id, &pagado, &fijo)
	if err == nil {
		// El técnico solo cambia los conceptos que la empresa dejó como no fijos.
		if !a.Autoriza && (fijo || a.Tecnico == nil) {
			return 0, fallo(http.StatusForbidden, "El costo de esta instalación ya está definido. Solo el administrador lo cambia.")
		}
		if pagado > 0 {
			return 0, fallo(http.StatusConflict, "La instalación ya tiene pagos. Para cambiarla, primero cancela esos pagos.")
		}
		if _, err := tx.ExecContext(ctx, `UPDATE cargo SET subtotal = ?, descuento = ?, descuento_motivo = ?, descuento_autorizo = ?, total = ? WHERE id_cargo = ?`,
			r.Subtotal, d.Monto, textoSi(con, d.Motivo), textoSi(con, a.Nombre), total, id); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM cargo_detalle WHERE cargofk = ?`, id); err != nil {
			return 0, err
		}
		if err := guardarRenglones(ctx, tx, id, []renglon{r}); err != nil {
			return 0, err
		}
		return id, auditar(ctx, tx, a, "cargo", id, "cambiar", detalle, ahora)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO cargo (categoria, fk_idempresa, usuariofk, solicitudfk, creado_por, creado_tecnicofk, subtotal, descuento, descuento_motivo, descuento_autorizo, total, fecha_creacion)
		SELECT 'INSTALACION', ?, k.usuariofk, k.id_solicitud, ?, ?, ?, ?, ?, ?, ?, ? FROM solicitud_contrato k WHERE k.id_solicitud = ?`,
		a.Empresa, a.Empleado, a.Tecnico, r.Subtotal, d.Monto, textoSi(con, d.Motivo), textoSi(con, a.Nombre), total, ahora, idContrato)
	if err != nil {
		return 0, err
	}
	if id, err = res.LastInsertId(); err != nil {
		return 0, err
	}
	if err := guardarRenglones(ctx, tx, id, []renglon{r}); err != nil {
		return 0, err
	}
	return id, auditar(ctx, tx, a, "cargo", id, "crear", detalle, ahora)
}

// cambiarInstalacion: el administrador define o corrige el costo de un contrato abierto.
func (s *servidor) cambiarInstalacion(w http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	id, err := idRuta(r)
	if err != nil {
		return nil, err
	}
	var d struct {
		IdConcepto      int64
		Descuento       dinero
		MotivoDescuento string
	}
	if err := leer(w, r, &d); err != nil {
		return nil, err
	}
	return s.ok(s.transaccion(r.Context(), func(tx *sql.Tx) error {
		if _, _, err := bloquear(r.Context(), tx, id, alcanceContrato(e)); err != nil {
			return err
		}
		_, err := ponerInstalacion(r.Context(), tx, e.actor(), id, d.IdConcepto, descuento{d.Descuento, d.MotivoDescuento}, s.ahora())
		return err
	}))
}

// ajustarCargo: descuento, garantía o cancelación después de registrado. Solo administrador y dueño.
func (s *servidor) ajustarCargo(w http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	id, err := idRuta(r)
	if err != nil {
		return nil, err
	}
	var d struct {
		Accion, Motivo string
		Descuento      dinero
	}
	if err := leer(w, r, &d); err != nil {
		return nil, err
	}
	if !motivoValido(&d.Motivo) {
		return nil, fallo(http.StatusBadRequest, "Escribe el motivo.")
	}
	ahora, ctx, a := s.ahora(), r.Context(), e.actor()
	return s.ok(s.transaccion(ctx, func(tx *sql.Tx) error {
		var categoria, estado string
		var usuario sql.NullInt64
		var subtotal, cubierto, pagado dinero
		err := tx.QueryRowContext(ctx, `SELECT categoria, estado, usuariofk, subtotal, garantia_monto, pagado FROM cargo WHERE id_cargo = ? AND fk_idempresa = ? FOR UPDATE`, id, e.Empresa).
			Scan(&categoria, &estado, &usuario, &subtotal, &cubierto, &pagado)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && !usuario.Valid) {
			return errSinCargo // Sin cliente todavía: se cambia desde su contrato.
		}
		if err != nil {
			return err
		}
		if ok, err := clienteAlcanzable(ctx, tx, e, usuario.Int64); err != nil || !ok {
			return errors.Join(err, errSinCargo)
		}
		if estado == "CANCELADO" || estado == "GARANTIA" {
			return fallo(http.StatusConflict, "Ese cargo ya no se puede modificar.")
		}
		detalle := map[string]any{"motivo": d.Motivo}
		switch d.Accion {
		case "descuento":
			x := descuento{d.Descuento, d.Motivo}
			if err := x.validar(a, subtotal-cubierto); err != nil {
				return err
			}
			if subtotal-cubierto-x.Monto < pagado {
				return fallo(http.StatusConflict, "Ya se pagaron "+pagado.pesos()+". El descuento no puede dejar el total por debajo de eso.")
			}
			detalle["descuento"] = x.Monto
			_, err = tx.ExecContext(ctx, `UPDATE cargo SET descuento = ?, descuento_motivo = ?, descuento_autorizo = ?, total = subtotal - garantia_monto - ? WHERE id_cargo = ?`,
				x.Monto, textoSi(x.Monto > 0, x.Motivo), textoSi(x.Monto > 0, a.Nombre), x.Monto, id)
		case "garantia":
			if categoria != servicioTec {
				return fallo(http.StatusBadRequest, "La garantía solo aplica a reparaciones.")
			}
			if pagado > 0 {
				return errConPagos
			}
			_, err = tx.ExecContext(ctx, `UPDATE cargo SET descuento = 0, descuento_motivo = NULL, descuento_autorizo = NULL, es_garantia = 1, garantia_monto = subtotal,
				garantia_motivo = ?, garantia_aplico = ?, total = 0 WHERE id_cargo = ?`, d.Motivo, a.Nombre, id)
		case "cancelar":
			if pagado > 0 {
				return errConPagos
			}
			_, err = tx.ExecContext(ctx, `UPDATE cargo SET fecha_cancelacion = ?, cancelo = ?, motivo_cancelacion = ? WHERE id_cargo = ?`, ahora, a.Nombre, d.Motivo, id)
		default:
			return fallo(http.StatusBadRequest, "Esa acción no existe.")
		}
		if err != nil {
			return err
		}
		return auditar(ctx, tx, a, "cargo", id, d.Accion, detalle, ahora)
	}))
}

var (
	errSinCargo = fallo(http.StatusNotFound, "No encontramos ese cargo.")
	errConPagos = fallo(http.StatusConflict, "Ese cargo ya tiene pagos. Primero hay que cancelarlos.")
)

func clienteAlcanzable(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, e empleado, idCliente int64) (ok bool, err error) {
	err = q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM usuario u WHERE `+condicionCliente(e)+`)`, idCliente, e.Empresa, e.ID).Scan(&ok)
	return ok, err
}

// ---- Pagos ----

type pago struct {
	ID         int64     `json:"id"`
	Folio      string    `json:"folio"`
	Categoria  string    `json:"categoria"`
	Monto      dinero    `json:"monto"`
	Anterior   dinero    `json:"saldoAnterior"`
	Metodo     string    `json:"metodo"`
	Referencia *string   `json:"referencia"`
	Concepto   string    `json:"concepto"`
	Recibio    string    `json:"recibio"`
	Fecha      time.Time `json:"fecha"`
	Estado     string    `json:"estado"`
	Motivo     *string   `json:"motivo"`
	Pidio      *string   `json:"pidio"`
	Cliente    string    `json:"cliente"`
	Colonia    string    `json:"colonia"`
}

func folioPago(categoria string, id int64) string {
	letra := "PT-"
	if categoria == instalacion {
		letra = "PI-"
	}
	n := strconv.FormatInt(id, 10)
	return letra + strings.Repeat("0", max(0, 6-len(n))) + n
}

const consultaPago = `SELECT p.id_pago, p.categoria, p.monto, p.saldo_anterior, m.nombre_metodo_pago, p.referencia, p.concepto, p.recibio, p.fecha, p.estado,
		p.cancelacion_motivo, p.cancelacion_pidio, COALESCE(CONCAT(u.nombre, ' ', u.apellido), CONCAT(k.nombre, ' ', k.apellidos), ''), COALESCE(cu.comentario, ck.comentario, '')
	FROM pago_adicional p JOIN metodo_pago m ON m.id_metodo_pago = p.metodofk
	LEFT JOIN usuario u ON u.id_usuario = p.usuariofk LEFT JOIN colonia cu ON cu.id = u.coloniafk
	LEFT JOIN solicitud_contrato k ON k.id_solicitud = p.solicitudfk LEFT JOIN colonia ck ON ck.id = k.coloniafk `

func (s *servidor) buscarPagos(ctx context.Context, donde string, args ...any) ([]pago, error) {
	filas, err := s.db.QueryContext(ctx, consultaPago+donde, args...)
	if err != nil {
		return nil, err
	}
	defer filas.Close()
	lista := []pago{}
	for filas.Next() {
		var p pago
		if err := filas.Scan(&p.ID, &p.Categoria, &p.Monto, &p.Anterior, &p.Metodo, &p.Referencia, &p.Concepto, &p.Recibio, &p.Fecha, &p.Estado, &p.Motivo, &p.Pidio, &p.Cliente, &p.Colonia); err != nil {
			return nil, err
		}
		p.Folio = folioPago(p.Categoria, p.ID)
		lista = append(lista, p)
	}
	return lista, filas.Err()
}

// cobro es lo que manda el formulario. El servidor calcula todo lo demás.
type cobro struct {
	Monto             dinero
	IdMetodo          int64
	Referencia, Clave string
}

// conceptoPago arma "Costo de reparación: reparación de fibra óptica, cambio de conector y cambio de contraseña."
func conceptoPago(categoria string, conceptos []string) string {
	titulo := "Costo de reparación"
	if categoria == instalacion {
		titulo = "Costo de instalación"
	}
	if len(conceptos) == 0 {
		return titulo + "."
	}
	partes := make([]string, len(conceptos))
	for i, c := range conceptos {
		letras := []rune(c)
		if len(letras) > 1 && unicode.IsLower(letras[1]) { // "Cambio" pasa a "cambio"; "TV" se queda igual.
			letras[0] = unicode.ToLower(letras[0])
		}
		partes[i] = string(letras)
	}
	t := strings.Join(partes, ", ")
	if n := len(partes) - 1; n > 0 {
		t = strings.Join(partes[:n], ", ") + " y " + partes[n]
	}
	t = titulo + ": " + t + "."
	if r := []rune(t); len(r) > 500 {
		t = string(r[:497]) + "..."
	}
	return t
}

// cobrar recibe un pago y lo reparte entre los cargos pendientes: primero el indicado y luego los más antiguos.
// "donde" elige los cargos (alias g). Repetir la misma clave regresa el pago que ya existe, sin cobrar otra vez.
func cobrar(ctx context.Context, tx *sql.Tx, a actor, c cobro, categoria string, primero int64, ahora time.Time, donde string, args ...any) (int64, error) {
	c.Referencia, c.Clave = strings.TrimSpace(c.Referencia), strings.TrimSpace(c.Clave)
	switch {
	case !a.Cobra:
		return 0, fallo(http.StatusForbidden, "No tienes permiso para recibir pagos. El cobro lo registra tu administrador o un cobrador.")
	case c.Monto <= 0 || c.Monto > montoMaximo:
		return 0, fallo(http.StatusBadRequest, "Escribe cuánto pagó el cliente.")
	case len(c.Clave) < 8 || len(c.Clave) > 40:
		return 0, fallo(http.StatusBadRequest, "No pudimos identificar la operación. Cierra la ventana y vuelve a intentar.")
	case largo(c.Referencia) > 80:
		return 0, fallo(http.StatusBadRequest, "La referencia no puede pasar de 80 letras.")
	}
	// Aparta los cargos: dos cobros al mismo tiempo se forman, no se enciman.
	filas, err := tx.QueryContext(ctx, `SELECT g.id_cargo, g.saldo, g.usuariofk, g.solicitudfk FROM cargo g WHERE g.fk_idempresa = ? AND g.categoria = ? AND `+donde+` ORDER BY g.id_cargo FOR UPDATE`,
		append([]any{a.Empresa, categoria}, args...)...)
	if err != nil {
		return 0, err
	}
	type deuda struct {
		id                 int64
		saldo              dinero
		usuario, solicitud sql.NullInt64
	}
	var deudas []deuda
	var debe dinero
	for filas.Next() {
		var d deuda
		if err := filas.Scan(&d.id, &d.saldo, &d.usuario, &d.solicitud); err != nil {
			filas.Close()
			return 0, err
		}
		debe += d.saldo
		deudas = append(deudas, d)
	}
	filas.Close()
	if err := filas.Err(); err != nil {
		return 0, err
	}
	var anterior int64
	var mismo bool
	err = tx.QueryRowContext(ctx, `SELECT id_pago, fk_idempresa = ? AND categoria = ? AND monto = ? AND recibido_por <=> ? AND recibido_tecnicofk <=> ? FROM pago_adicional WHERE clave = ?`,
		a.Empresa, categoria, c.Monto, a.Empleado, a.Tecnico, c.Clave).Scan(&anterior, &mismo)
	if err == nil {
		if !mismo {
			return 0, fallo(http.StatusConflict, "Esa operación ya se usó para otro pago. Cierra la ventana y vuelve a intentar.")
		}
		return anterior, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	switch {
	case debe == 0:
		return 0, fallo(http.StatusConflict, "No hay nada pendiente por cobrar.")
	case c.Monto > debe:
		return 0, fallo(http.StatusConflict, "El pago es mayor que lo que se debe ("+debe.pesos()+").")
	}
	var existe bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM metodo_pago WHERE id_metodo_pago = ?)`, c.IdMetodo).Scan(&existe); err != nil {
		return 0, err
	} else if !existe {
		return 0, fallo(http.StatusBadRequest, "Elige el método de pago.")
	}

	slices.SortStableFunc(deudas, func(x, y deuda) int {
		if (x.id == primero) == (y.id == primero) {
			return 0
		} else if x.id == primero {
			return -1
		}
		return 1
	})
	type parte struct {
		id    int64
		monto dinero
	}
	var partes []parte
	var conceptos []string
	resto := c.Monto
	for _, d := range deudas {
		m := min(resto, d.saldo)
		if m == 0 {
			continue
		}
		resto -= m
		partes = append(partes, parte{d.id, m})
		nombres, err := tx.QueryContext(ctx, `SELECT concepto FROM cargo_detalle WHERE cargofk = ? ORDER BY id`, d.id)
		if err != nil {
			return 0, err
		}
		for nombres.Next() {
			var n string
			if err := nombres.Scan(&n); err != nil {
				nombres.Close()
				return 0, err
			}
			if !slices.Contains(conceptos, n) {
				conceptos = append(conceptos, n)
			}
		}
		nombres.Close()
		if err := nombres.Err(); err != nil {
			return 0, err
		}
	}
	var solicitud any
	if categoria == instalacion {
		solicitud = deudas[0].solicitud
	}
	responde, err := respondePor(ctx, tx, a, partes[0].id)
	if err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO pago_adicional (categoria, fk_idempresa, usuariofk, solicitudfk, monto, saldo_anterior, metodofk, referencia, concepto, recibido_por, recibido_tecnicofk, recibio, corte_de, fecha, clave)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, categoria, a.Empresa, deudas[0].usuario, solicitud, c.Monto, debe, c.IdMetodo, textoOpcional(c.Referencia),
		conceptoPago(categoria, conceptos), a.Empleado, a.Tecnico, a.Nombre, responde, ahora, c.Clave)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	for _, p := range partes {
		if _, err := tx.ExecContext(ctx, `INSERT INTO pago_adicional_cargo (pagofk, cargofk, monto) VALUES (?, ?, ?)`, id, p.id, p.monto); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE cargo SET pagado = pagado + ? WHERE id_cargo = ?`, p.monto, p.id); err != nil {
			return 0, err
		}
	}
	return id, auditar(ctx, tx, a, "pago", id, "cobrar", map[string]any{"monto": c.Monto, "saldoAnterior": debe, "metodo": c.IdMetodo, "referencia": c.Referencia}, ahora)
}

// respondePor dice en qué corte entra el dinero. El técnico lo entrega, así que se suma a quien levantó la orden.
// Si la levantó el dueño, o llegó por la página web, se suma al administrador del técnico.
func respondePor(ctx context.Context, tx *sql.Tx, a actor, idCargo int64) (any, error) {
	if a.Empleado != nil {
		return a.Empleado, nil
	}
	var id int64
	err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT c.id FROM cargo g LEFT JOIN ticket k ON k.id_ticket = g.ticketfk LEFT JOIN solicitud_contrato s ON s.id_solicitud = g.solicitudfk
			JOIN cliente c ON c.id = COALESCE(k.creado_por, s.levantado_por) AND c.puestofk IN (1, 2) WHERE g.id_cargo = ?), t.administrador_fk)
		FROM tecnico t WHERE t.id_tecnico = ?`, idCargo, a.Tecnico).Scan(&id)
	return id, err
}

func (s *servidor) pagarCliente(w http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	id, err := idRuta(r)
	if err != nil {
		return nil, err
	}
	var d struct {
		cobro
		Categoria string
		IdCargo   int64
	}
	if err := leer(w, r, &d); err != nil {
		return nil, err
	}
	if d.Categoria != instalacion && d.Categoria != servicioTec {
		return nil, fallo(http.StatusBadRequest, "Indica si el pago es de instalación o de servicio técnico.")
	}
	if ok, err := clienteAlcanzable(r.Context(), s.db, e, id); err != nil || !ok {
		return nil, errors.Join(err, errSinCliente)
	}
	var idPago int64
	err = s.transaccion(r.Context(), func(tx *sql.Tx) (err error) {
		idPago, err = cobrar(r.Context(), tx, e.actor(), d.cobro, d.Categoria, d.IdCargo, s.ahora(), `g.usuariofk = ?`, id)
		return err
	})
	return map[string]int64{"idPago": idPago}, err
}

func (s *servidor) pagarContrato(w http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	id, err := idRuta(r)
	if err != nil {
		return nil, err
	}
	var d cobro
	if err := leer(w, r, &d); err != nil {
		return nil, err
	}
	a := alcanceContrato(e)
	var ok bool
	if err := s.db.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM solicitud_contrato k WHERE k.id_solicitud = ? AND `+a.donde+`)`, append([]any{id}, a.args...)...).Scan(&ok); err != nil || !ok {
		return nil, errors.Join(err, errSinContrato)
	}
	var idPago int64
	err = s.transaccion(r.Context(), func(tx *sql.Tx) (err error) {
		idPago, err = cobrar(r.Context(), tx, e.actor(), d, instalacion, 0, s.ahora(), `g.solicitudfk = ?`, id)
		return err
	})
	return map[string]int64{"idPago": idPago}, err
}

var errSinCliente = fallo(http.StatusNotFound, "No encontramos a ese cliente entre tus colonias.")
var errSinPago = fallo(http.StatusNotFound, "No encontramos ese pago.")

// pedirCancelacion marca el pago "en revisión". Sigue contando hasta que el dueño lo apruebe, igual que en las mensualidades.
func (s *servidor) pedirCancelacion(w http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	id, err := idRuta(r)
	if err != nil {
		return nil, err
	}
	var d struct{ Motivo string }
	if err := leer(w, r, &d); err != nil {
		return nil, err
	}
	if !motivoValido(&d.Motivo) {
		return nil, fallo(http.StatusBadRequest, "Escribe por qué hay que cancelar el pago.")
	}
	g, err := s.gente(r.Context(), e, "todo")
	if err != nil {
		return nil, err
	}
	ahora := s.ahora()
	return s.ok(s.transaccion(r.Context(), func(tx *sql.Tx) error {
		donde, args := g.filtro(responsable)
		var estado string
		err := tx.QueryRowContext(r.Context(), `SELECT p.estado FROM pago_adicional p WHERE p.id_pago = ? AND p.fk_idempresa = ? AND `+donde+` FOR UPDATE`, append([]any{id, e.Empresa}, args...)...).Scan(&estado)
		if errors.Is(err, sql.ErrNoRows) {
			return errSinPago
		}
		if err != nil {
			return err
		}
		if estado != "APLICADO" {
			return fallo(http.StatusConflict, "Ese pago ya está en revisión o cancelado.")
		}
		if _, err := tx.ExecContext(r.Context(), `UPDATE pago_adicional SET estado = 'EN_REVISION', cancelacion_motivo = ?, cancelacion_pidio = ?, cancelacion_fecha = ? WHERE id_pago = ?`,
			d.Motivo, e.Nombre, ahora, id); err != nil {
			return err
		}
		return auditar(r.Context(), tx, e.actor(), "pago", id, "pedir_cancelacion", map[string]any{"motivo": d.Motivo}, ahora)
	}))
}

func (s *servidor) cancelacionesPendientes(_ http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	return s.buscarPagos(r.Context(), `WHERE p.fk_idempresa = ? AND p.estado = 'EN_REVISION' ORDER BY p.cancelacion_fecha`, e.Empresa)
}

// resolverCancelacion: al aprobar, el pago queda guardado como CANCELADO y la deuda regresa al cliente.
func (s *servidor) resolverCancelacion(w http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	id, err := idRuta(r)
	if err != nil {
		return nil, err
	}
	var d struct{ Aprobar *bool }
	if err := leer(w, r, &d); err != nil {
		return nil, err
	}
	if d.Aprobar == nil {
		return nil, fallo(http.StatusBadRequest, "Indica si apruebas o rechazas la cancelación.")
	}
	ahora, ctx := s.ahora(), r.Context()
	return s.ok(s.transaccion(ctx, func(tx *sql.Tx) error {
		estado, accion := "APLICADO", "rechazar_cancelacion"
		if *d.Aprobar {
			estado, accion = "CANCELADO", "aprobar_cancelacion"
		}
		res, err := tx.ExecContext(ctx, `UPDATE pago_adicional SET estado = ?, resolvio = ?, fecha_resolucion = ? WHERE id_pago = ? AND fk_idempresa = ? AND estado = 'EN_REVISION'`,
			estado, e.Nombre, ahora, id, e.Empresa)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fallo(http.StatusConflict, "Esa solicitud ya se resolvió. Actualiza la lista.")
		}
		if *d.Aprobar {
			if _, err := tx.ExecContext(ctx, `UPDATE cargo g JOIN pago_adicional_cargo z ON z.cargofk = g.id_cargo SET g.pagado = g.pagado - z.monto WHERE z.pagofk = ?`, id); err != nil {
				return err
			}
		}
		return auditar(ctx, tx, e.actor(), "pago", id, accion, nil, ahora)
	}))
}
