package main

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
)

// Cierre de un reporte: diagnóstico, trabajos realizados, cargo, garantía y, si lo hay, el pago. Todo o nada.

func unicos(ids []int64) []int64 {
	lista := []int64{}
	for _, id := range ids {
		if id > 0 && !slices.Contains(lista, id) {
			lista = append(lista, id)
		}
	}
	return lista
}

func anotarFallos(ctx context.Context, tx *sql.Tx, id int64, etapa string, fallos []int64) error {
	for _, f := range fallos {
		res, err := tx.ExecContext(ctx, `INSERT INTO ticket_incidencia (ticketfk, tipo_fallofk, etapa) SELECT ?, id_tipo_fallo, ? FROM tipo_fallo WHERE id_tipo_fallo = ? AND activo = 1`, id, etapa, f)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fallo(http.StatusBadRequest, "Una de las fallas elegidas ya no está en el catálogo. Vuelve a elegir.")
		}
	}
	return nil
}

// fichaPersonal: el detalle con su cargo. Los importes solo los ve quien puede consultar a ese cliente.
func (s *servidor) fichaPersonal(r *http.Request, e empleado) (ticket, error) {
	propio := alcanceGestion(e)
	if e.Puesto == puestoCobrador {
		propio.donde = "FALSE AND " + propio.donde // El cobrador solo consulta.
	}
	k, err := s.detalle(r, e.Empresa, propio)
	if err != nil {
		return k, err
	}
	if k.VeCobro = k.creadoPor == e.ID; !k.VeCobro {
		if k.VeCobro, err = clienteAlcanzable(r.Context(), s.db, e, k.IDCliente); err != nil {
			return k, err
		}
	}
	return k, s.agregarCargo(r.Context(), &k)
}

func (s *servidor) fichaTecnicoTicket(r *http.Request, t tecnico) (ticket, error) {
	k, err := s.detalle(r, t.Empresa, alcanceTecnico(t))
	if err != nil {
		return k, err
	}
	k.VeCobro = k.Gestiona
	return k, s.agregarCargo(r.Context(), &k)
}

func (s *servidor) agregarCargo(ctx context.Context, k *ticket) (err error) {
	if k.VeCobro {
		k.Cargo, err = s.buscarCargo(ctx, `WHERE g.ticketfk = ?`, k.ID)
	}
	return err
}

// deudaTecnica suma lo que el cliente todavía debe de reparaciones anteriores.
func deudaTecnica(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, idCliente, empresa int64) (d dinero, err error) {
	err = q.QueryRowContext(ctx, `SELECT COALESCE(SUM(saldo), 0) FROM cargo WHERE usuariofk = ? AND fk_idempresa = ? AND categoria = 'TECNICO'`, idCliente, empresa).Scan(&d)
	return d, err
}

func (s *servidor) cierrePersonal(_ http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	k, err := s.fichaPersonal(r, e)
	return s.datosCierre(r.Context(), k, e.actor(), err)
}

func (s *servidor) cierreTecnico(_ http.ResponseWriter, r *http.Request, t tecnico) (any, error) {
	k, err := s.fichaTecnicoTicket(r, t)
	return s.datosCierre(r.Context(), k, t.actor(), err)
}

// datosCierre trae lo que necesita el formulario: los servicios con el precio de la empresa, los métodos y la deuda anterior.
func (s *servidor) datosCierre(ctx context.Context, k ticket, a actor, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	if !k.Gestiona {
		return nil, fallo(http.StatusForbidden, "Este reporte no está a tu cargo.")
	}
	servicios, err := s.servicios(ctx, a.Empresa)
	if err != nil {
		return nil, err
	}
	metodos, err := s.metodosPago(ctx)
	if err != nil {
		return nil, err
	}
	deuda, err := deudaTecnica(ctx, s.db, k.IDCliente, a.Empresa)
	if err != nil {
		return nil, err
	}
	var pagado dinero
	if k.Cargo != nil { // Lo que falta de esta misma orden se cobra aquí: no es deuda anterior.
		pagado, deuda = k.Cargo.Pagado, deuda-k.Cargo.Saldo
	}
	lista, err := previstos(ctx, s.db, k.ID, a.Empresa)
	return map[string]any{"servicios": servicios, "metodos": metodos, "deudaAnterior": deuda, "cobra": a.Cobra, "autoriza": a.Autoriza, "previstos": lista, "pagado": pagado}, err
}

// datosCobro alimenta la ventana de cobro: lo que debe de esa categoría, desglosado, y los métodos.
func (s *servidor) datosCobro(_ http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	id, err := idRuta(r)
	if err != nil {
		return nil, err
	}
	categoria := r.URL.Query().Get("categoria")
	if ok, err := clienteAlcanzable(r.Context(), s.db, e, id); err != nil || !ok {
		return nil, mezclar(err, errSinCliente)
	}
	cargos, err := s.buscarCargos(r.Context(), `WHERE g.usuariofk = ? AND g.fk_idempresa = ? AND g.categoria = ? AND g.saldo > 0 ORDER BY g.id_cargo`, id, e.Empresa, categoria)
	if err != nil {
		return nil, err
	}
	metodos, err := s.metodosPago(r.Context())
	return map[string]any{"cargos": cargos, "metodos": metodos}, err
}

type trabajo struct {
	ID            int64
	Cantidad      int
	Observaciones string
	SeCobra       bool // Con garantía: este trabajo no lo cubre y se cobra aparte.
}

type datosDelCierre struct {
	Solucion, Diagnostico string
	Hallazgos             []int64
	Trabajos              []trabajo
	SinTrabajos           bool // Fue, revisó y no hubo nada que reparar.
	Garantia              bool
	MotivoGarantia        string
	Descuento             dinero
	MotivoDescuento       string
	TotalVisto            *dinero // El total que mostraba la pantalla al confirmar.
	Pago                  *cobro
}

func (d *datosDelCierre) validar() error {
	d.Solucion, d.Diagnostico = strings.TrimSpace(d.Solucion), strings.TrimSpace(d.Diagnostico)
	d.Hallazgos = unicos(d.Hallazgos)
	switch {
	case largo(d.Solucion) < 10 || largo(d.Solucion) > 2000:
		return fallo(http.StatusBadRequest, "Describe qué hiciste para resolverlo (mínimo 10 caracteres).")
	case largo(d.Diagnostico) > 2000:
		return fallo(http.StatusBadRequest, "El diagnóstico no puede pasar de 2000 caracteres.")
	case len(d.Hallazgos) > 8:
		return fallo(http.StatusBadRequest, "Elige como máximo 8 fallas encontradas.")
	case len(d.Trabajos) == 0 && !d.SinTrabajos:
		return fallo(http.StatusBadRequest, "Agrega los trabajos que hiciste, o marca que no hubo reparación. Si no ves esas opciones, actualiza la página.")
	case len(d.Trabajos) > 0 && d.SinTrabajos:
		return fallo(http.StatusBadRequest, "Agrega los trabajos o marca que no hubo reparación, no las dos cosas.")
	case len(d.Trabajos) > 30:
		return fallo(http.StatusBadRequest, "Son demasiados trabajos para un solo reporte.")
	case d.Garantia && d.SinTrabajos:
		return fallo(http.StatusBadRequest, "La garantía necesita al menos un trabajo realizado.")
	case d.Garantia && !motivoValido(&d.MotivoGarantia):
		return fallo(http.StatusBadRequest, "Escribe por qué aplica la garantía.")
	case d.Garantia && d.Descuento != 0:
		return fallo(http.StatusBadRequest, "Con garantía no hay descuento: el cliente no paga nada.")
	}
	vistos := map[int64]bool{}
	for i := range d.Trabajos {
		t := &d.Trabajos[i]
		t.Observaciones = strings.TrimSpace(t.Observaciones)
		switch {
		case vistos[t.ID]:
			return fallo(http.StatusBadRequest, "Un trabajo está repetido. Aumenta su cantidad en lugar de agregarlo dos veces.")
		case t.Cantidad < 1 || t.Cantidad > 99:
			return fallo(http.StatusBadRequest, "La cantidad debe ir de 1 a 99.")
		case largo(t.Observaciones) > 255:
			return fallo(http.StatusBadRequest, "Las observaciones de un trabajo no pueden pasar de 255 letras.")
		}
		vistos[t.ID] = true
	}
	return nil
}

func (s *servidor) cerrarReporte(w http.ResponseWriter, r *http.Request, t tecnico) (any, error) {
	return s.cerrar(w, r, t.actor(), alcanceTecnico(t), "'ATENDIENDO'")
}

// cerrarPersonal: el administrador lo resuelve por el técnico. Debe tener técnico, para saber quién hizo el trabajo.
func (s *servidor) cerrarPersonal(w http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	return s.cerrar(w, r, e.actor(), alcanceGestion(e), "'ASIGNADO','TOMADO','ATENDIENDO'")
}

func (s *servidor) cerrar(w http.ResponseWriter, r *http.Request, a actor, suyo alcance, desde string) (any, error) {
	id, err := idRuta(r)
	if err != nil {
		return nil, err
	}
	var d datosDelCierre
	if err := leer(w, r, &d); err != nil {
		return nil, err
	}
	if err := d.validar(); err != nil {
		return nil, err
	}
	ahora, ctx := s.ahora(), r.Context()
	var idCargo, idPago int64
	err = s.transaccion(ctx, func(tx *sql.Tx) error {
		var cliente, tec int64
		var sinCosto bool
		err := tx.QueryRowContext(ctx, `SELECT k.usuariofk, k.tecnicofk, k.sin_costo FROM ticket k WHERE k.id_ticket = ? AND `+suyo.donde+` AND k.tecnicofk IS NOT NULL AND k.estado IN (`+desde+`) FOR UPDATE`,
			append([]any{id}, suyo.args...)...).Scan(&cliente, &tec, &sinCosto)
		if errors.Is(err, sql.ErrNoRows) {
			return fallo(http.StatusConflict, "Este reporte cambió de estado o ya no está a tu cargo. Actualiza la lista.")
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE ticket SET estado = 'CERRADO', fecha_cierre = ?, solucion = ?, diagnostico = ? WHERE id_ticket = ?`, ahora, d.Solucion, textoOpcional(d.Diagnostico), id); err != nil {
			return err
		}
		if err := anotarFallos(ctx, tx, id, "DIAGNOSTICO", d.Hallazgos); err != nil {
			return err
		}
		if idCargo, err = cargarReparacion(ctx, tx, a, &d, id, cliente, tec, sinCosto, ahora); err != nil {
			return err
		}
		if d.Pago != nil && d.Pago.Monto != 0 {
			if idPago, err = cobrar(ctx, tx, a, *d.Pago, servicioTec, idCargo, ahora, `g.usuariofk = ?`, cliente); err != nil {
				return err
			}
		}
		return anotar(ctx, tx, id, "CERRADO", a.Nombre, tec, ahora)
	})
	return map[string]int64{"idCargo": idCargo, "idPago": idPago}, err
}

// cargarReparacion calcula el cargo con los precios vigentes de la empresa y los deja copiados en el desglose.
// Si la orden ya se había cobrado en oficina, completa ese mismo cargo y respeta los precios que se pagaron.
func cargarReparacion(ctx context.Context, tx *sql.Tx, a actor, d *datosDelCierre, idTicket, cliente, tec int64, sinCosto bool, ahora time.Time) (int64, error) {
	var idCargo int64
	var pagado dinero
	if err := tx.QueryRowContext(ctx, `SELECT id_cargo, pagado FROM cargo WHERE ticketfk = ? FOR UPDATE`, idTicket).Scan(&idCargo, &pagado); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	antes, err := previstos(ctx, tx, idTicket, a.Empresa)
	if err != nil {
		return 0, err
	}
	precioPagado := map[int64]dinero{}
	for _, p := range antes {
		if p.Pagado {
			precioPagado[p.ID] = *p.Precio
		}
		if a.Autoriza || (!p.Fijo && !p.Pagado) || slices.ContainsFunc(d.Trabajos, func(t trabajo) bool { return t.ID == p.ID }) {
			continue
		}
		if p.Pagado {
			return 0, fallo(http.StatusForbidden, "“"+p.Nombre+"” ya está pagado. Si no se hizo, avisa a tu administrador.")
		}
		return 0, fallo(http.StatusForbidden, "“"+p.Nombre+"” es un cargo fijo. Solo el administrador o el dueño lo pueden quitar.")
	}
	if d.Garantia && pagado > 0 {
		return 0, fallo(http.StatusConflict, "El cliente ya pagó "+pagado.pesos()+" de esta orden. Para aplicar garantía, primero hay que cancelar ese pago.")
	}
	var subtotal, cubierto dinero
	renglones := []renglon{}
	for _, t := range d.Trabajos {
		x := renglon{Cantidad: t.Cantidad, idFallo: t.ID}
		var precio *dinero
		var fijo bool
		err := tx.QueryRowContext(ctx, `SELECT f.descripcion, v.precio, COALESCE(v.fijo, 0) FROM tipo_fallo f LEFT JOIN precio_servicio v ON v.tipo_fallofk = f.id_tipo_fallo AND v.fk_idempresa = ?
			WHERE f.id_tipo_fallo = ? AND f.activo = 1`, a.Empresa, t.ID).Scan(&x.Concepto, &precio, &fijo)
		if errors.Is(err, sql.ErrNoRows) {
			return 0, fallo(http.StatusBadRequest, "Uno de los trabajos ya no está en el catálogo. Vuelve a elegirlo.")
		}
		if err != nil {
			return 0, err
		}
		if p, ok := precioPagado[t.ID]; ok {
			precio = &p
		}
		if precio == nil {
			return 0, sinPrecio(x.Concepto)
		}
		if d.Garantia && !t.SeCobra && fijo && !a.Autoriza && !sinCosto {
			return 0, fallo(http.StatusForbidden, "“"+x.Concepto+"” es un cargo fijo y la garantía no lo cubre. Márcalo como “se cobra aparte”.")
		}
		x.Precio, x.Subtotal = *precio, *precio*dinero(t.Cantidad)
		if t.Observaciones != "" {
			x.Observaciones = &t.Observaciones
		}
		subtotal += x.Subtotal
		if d.Garantia && !t.SeCobra {
			cubierto += x.Subtotal
		}
		renglones = append(renglones, x)
	}
	desc := descuento{d.Descuento, d.MotivoDescuento}
	if err := desc.validar(a, subtotal); err != nil {
		return 0, err
	}
	total := subtotal - desc.Monto - cubierto
	if d.TotalVisto != nil && *d.TotalVisto != total {
		return 0, fallo(http.StatusConflict, "Los precios cambiaron mientras llenabas el reporte. El total ahora es "+total.pesos()+". Revisa y confirma de nuevo.")
	}
	if total < pagado {
		return 0, fallo(http.StatusConflict, "El cliente ya pagó "+pagado.pesos()+" de esta orden y el total quedaría en "+total.pesos()+". Primero hay que cancelar ese pago.")
	}
	// Garantía completa: no se paga nada. Parcial: el cargo sigue vivo por lo que se cobra aparte.
	con, conGarantia, completa := desc.Monto > 0, d.Garantia, d.Garantia && total == 0
	detalle := map[string]any{"ticket": idTicket, "subtotal": subtotal, "descuento": desc.Monto, "motivoDescuento": desc.Motivo,
		"garantia": cubierto, "motivoGarantia": d.MotivoGarantia, "total": total}
	if idCargo > 0 {
		if _, err := tx.ExecContext(ctx, `UPDATE cargo SET tecnicofk = ?, subtotal = ?, descuento = ?, descuento_motivo = ?, descuento_autorizo = ?, es_garantia = ?, garantia_monto = ?, garantia_motivo = ?, garantia_aplico = ?, total = ?,
				fecha_cancelacion = NULL, cancelo = NULL, motivo_cancelacion = NULL WHERE id_cargo = ?`,
			tec, subtotal, desc.Monto, textoSi(con, desc.Motivo), textoSi(con, a.Nombre), completa, cubierto, textoSi(conGarantia, d.MotivoGarantia), textoSi(conGarantia, a.Nombre), total, idCargo); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM cargo_detalle WHERE cargofk = ?`, idCargo); err != nil {
			return 0, err
		}
		if err := guardarRenglones(ctx, tx, idCargo, renglones); err != nil {
			return 0, err
		}
		return idCargo, auditar(ctx, tx, a, "cargo", idCargo, "completar", detalle, ahora)
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO cargo (categoria, fk_idempresa, usuariofk, ticketfk, tecnicofk, creado_por, creado_tecnicofk, subtotal, descuento, descuento_motivo, descuento_autorizo,
			es_garantia, garantia_monto, garantia_motivo, garantia_aplico, total, fecha_creacion) VALUES ('TECNICO', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.Empresa, cliente, idTicket, tec, a.Empleado, a.Tecnico, subtotal, desc.Monto, textoSi(con, desc.Motivo), textoSi(con, a.Nombre),
		completa, cubierto, textoSi(conGarantia, d.MotivoGarantia), textoSi(conGarantia, a.Nombre), total, ahora)
	if duplicado(err) {
		return 0, fallo(http.StatusConflict, "Ese reporte ya tiene su cargo registrado.")
	}
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if err := guardarRenglones(ctx, tx, id, renglones); err != nil {
		return 0, err
	}
	return id, auditar(ctx, tx, a, "cargo", id, "crear", detalle, ahora)
}
