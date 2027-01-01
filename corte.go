package main

import (
	"context"
	"database/sql"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Corte de caja: dinero que de verdad entró en el periodo, separado en mensualidades, instalaciones y servicios técnicos.
// Cada pago cuenta una sola vez, en la fecha en que se recibió y a nombre de quien responde por él.
// Un técnico no tiene corte propio: lo que cobra en el domicilio lo entrega, y se suma a quien levantó la orden.

// responsable es la columna de esa persona en pago_adicional (alias p). Los COALESCE cubren pagos guardados por la versión anterior del servicio.
const responsable = `COALESCE(p.corte_de, p.recibido_por, (SELECT rt.administrador_fk FROM tecnico rt WHERE rt.id_tecnico = p.recibido_tecnicofk))`

type persona struct {
	Clave         string `json:"clave"` // emp:12
	Nombre        string `json:"nombre"`
	Puesto        string `json:"puesto"` // administrador o cobrador
	Administrador int64  `json:"idAdministrador"`
	Activo        bool   `json:"activo"`
	id            int64
}

// personas lista a quienes cada quien puede consultar: el cobrador, a nadie más; el administrador, a sus cobradores; el dueño, a toda su empresa.
// Incluye a los dados de baja, porque su dinero sigue contando.
func (s *servidor) personas(ctx context.Context, e empleado) ([]persona, error) {
	if e.Puesto == puestoCobrador {
		return []persona{}, nil
	}
	filas, err := s.db.QueryContext(ctx, `SELECT p.id, CONCAT(p.nombre, ' ', p.apellidos), IF(p.puestofk = 1, 'administrador', 'cobrador'), IF(p.puestofk = 1, p.id, COALESCE(p.administrador_fk, 0)), COALESCE(p.activo, 0) <> 1
		FROM cliente p WHERE p.fk_idempresa = ? AND p.puestofk IN (1, 2) AND p.id <> ? AND (? = -1 OR (p.puestofk = 2 AND p.administrador_fk = ?))
		ORDER BY p.puestofk, 5 DESC, 2`, e.Empresa, e.ID, e.Jefe, e.Jefe)
	if err != nil {
		return nil, err
	}
	defer filas.Close()
	lista := []persona{}
	for filas.Next() {
		var p persona
		if err := filas.Scan(&p.id, &p.Nombre, &p.Puesto, &p.Administrador, &p.Activo); err != nil {
			return nil, err
		}
		p.Clave = "emp:" + strconv.FormatInt(p.id, 10)
		lista = append(lista, p)
	}
	return lista, filas.Err()
}

// grupo es el conjunto de personas cuyos cobros se suman. "todos" incluye pagos antiguos sin responsable.
type grupo struct {
	todos     bool
	empleados []any
}

func (g grupo) filtro(columna string) (string, []any) {
	if g.todos {
		return "TRUE", nil
	}
	if len(g.empleados) == 0 {
		return "FALSE", nil
	}
	return columna + " IN (" + signos(len(g.empleados)) + ")", g.empleados
}

// gente convierte la opción elegida en personas concretas y rechaza a quien no esté bajo el mando de quien consulta.
//
//	todo        toda su estructura (el dueño, toda la empresa)
//	yo          solo lo que recibió quien consulta
//	cobradores  todos sus cobradores, sin lo suyo
//	admin:ID    un administrador con sus cobradores (solo el dueño)
//	emp:ID      una sola persona
func (s *servidor) gente(ctx context.Context, e empleado, quien string) (grupo, error) {
	yo := grupo{empleados: []any{e.ID}}
	if e.Puesto == puestoCobrador {
		if quien != "" && quien != "todo" && quien != "yo" && quien != "emp:"+strconv.FormatInt(e.ID, 10) {
			return grupo{}, errGente
		}
		return yo, nil
	}
	if quien == "yo" {
		return yo, nil
	}
	if e.Puesto == puestoDueno && (quien == "" || quien == "todo") {
		return grupo{todos: true}, nil
	}
	lista, err := s.personas(ctx, e)
	if err != nil {
		return grupo{}, err
	}
	g := grupo{}
	if quien == "" || quien == "todo" {
		g = yo
	}
	admin, esAdmin := strings.CutPrefix(quien, "admin:")
	hallado := false
	for _, p := range lista {
		incluye := quien == "" || quien == "todo" || p.Clave == quien || (quien == "cobradores" && p.Puesto == "cobrador") ||
			(esAdmin && e.Puesto == puestoDueno && strconv.FormatInt(p.Administrador, 10) == admin)
		if !incluye {
			continue
		}
		hallado = true
		g.empleados = append(g.empleados, p.id)
	}
	if !hallado && (esAdmin || strings.Contains(quien, ":")) {
		return grupo{}, errGente
	}
	return g, nil
}

var errGente = fallo(http.StatusForbidden, "No puedes consultar los cobros de esa persona.")

func (s *servidor) filtrosCorte(_ http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	lista, err := s.personas(r.Context(), e)
	if err != nil {
		return nil, err
	}
	return map[string]any{"personas": lista}, nil
}

type movimiento struct {
	Categoria   string  `json:"categoria"`
	Folio       string  `json:"folio"`
	Cliente     string  `json:"nombre"`
	Colonia     string  `json:"colonia"`
	Fecha       string  `json:"fechaPago"`
	Hora        string  `json:"hora"`
	Concepto    string  `json:"concepto"`
	Metodo      string  `json:"metodo"`
	Efectivo    bool    `json:"efectivo"`
	Monto       dinero  `json:"monto"`
	Responsable string  `json:"responsable"`
	Cobro       *string `json:"cobroTecnico"` // Técnico que lo cobró en el domicilio y lo entrega al responsable.
	Persona     string  `json:"idPersona"`
	Puesto      string  `json:"puesto"`
	Paquete     *int64  `json:"idServicioContratado"`
	Referencia  *string `json:"referencia"`
	idMetodo    int64
}

type sumaCorte struct {
	Nombre      string `json:"nombre"`
	Puesto      string `json:"puesto,omitempty"`
	Efectivo    bool   `json:"efectivo,omitempty"`
	Operaciones int    `json:"operaciones"`
	Total       dinero `json:"total"`
}

type categoriaCorte struct {
	Categoria    string       `json:"categoria"`
	Operaciones  int          `json:"operaciones"`
	Total        dinero       `json:"total"`
	Responsables []*sumaCorte `json:"responsables"`
	Metodos      []*sumaCorte `json:"metodos"`
}

var ordenCategorias = []string{mensualidad, instalacion, servicioTec}

func (s *servidor) corteCaja(_ http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	q, ctx := r.URL.Query(), r.Context()
	if q.Get("desde") == "" || q.Get("hasta") == "" {
		return nil, fallo(http.StatusBadRequest, "Elige las fechas del corte.")
	}
	desde, fin, err := s.rango(r)
	if err != nil {
		return nil, err
	}
	pedidas := map[string]bool{}
	for _, c := range strings.Split(q.Get("categorias"), ",") {
		if c = strings.TrimSpace(c); c == "" {
			continue
		} else if c != mensualidad && c != instalacion && c != servicioTec {
			return nil, fallo(http.StatusBadRequest, "La categoría no es válida.")
		}
		pedidas[c] = true
	}
	if len(pedidas) == 0 {
		pedidas = map[string]bool{mensualidad: true, instalacion: true, servicioTec: true}
	}
	g, err := s.gente(ctx, e, q.Get("quien"))
	if err != nil {
		return nil, err
	}

	movs := []movimiento{}
	leerFilas := func(consulta string, args []any) error {
		filas, err := s.db.QueryContext(ctx, consulta, args...)
		if err != nil {
			return err
		}
		defer filas.Close()
		for filas.Next() {
			var m movimiento
			var id int64
			if err := filas.Scan(&m.Categoria, &id, &m.Cliente, &m.Colonia, &m.Fecha, &m.Hora, &m.Concepto, &m.idMetodo, &m.Metodo, &m.Monto, &m.Responsable, &m.Puesto, &m.Persona, &m.Paquete, &m.Referencia, &m.Cobro); err != nil {
				return err
			}
			m.Efectivo = strings.EqualFold(strings.TrimSpace(m.Metodo), "efectivo")
			if m.Folio = "M-" + strconv.FormatInt(id, 10); m.Categoria != mensualidad {
				m.Folio = folioPago(m.Categoria, id)
			}
			movs = append(movs, m)
		}
		return filas.Err()
	}
	puesto := `CASE c.puestofk WHEN 1 THEN 'administrador' WHEN 2 THEN 'cobrador' WHEN 3 THEN 'dueno' ELSE '' END`
	if pedidas[mensualidad] {
		donde, args := g.filtro("p.fk_cliente")
		args = append([]any{e.Empresa, desde.Format("2006-01-02"), fin.AddDate(0, 0, -1).Format("2006-01-02")}, args...)
		// EXISTS sobre historial: aunque un pago tuviera dos renglones ahí, aquí cuenta una vez.
		if err := leerFilas(`SELECT 'MENSUALIDAD', p.id_pago, CONCAT(TRIM(u.nombre), ' ', TRIM(u.apellido)), COALESCE(z.comentario, ''), p.fecha_pago, p.hora, p.concepto,
				m.id_metodo_pago, m.nombre_metodo_pago, p.monto, COALESCE(CONCAT(c.nombre, ' ', c.apellidos), 'Sin responsable registrado'), COALESCE(`+puesto+`, ''), COALESCE(CONCAT('emp:', c.id), ''),
				p.servicio_contratado_fk, NULL, NULL
			FROM pagos p JOIN historial h ON h.fk_pago = p.id_pago AND NOT EXISTS (SELECT 1 FROM historial h2 WHERE h2.fk_pago = p.id_pago AND h2.id_historial < h.id_historial)
			JOIN usuario u ON u.id_usuario = h.fk_usuario JOIN metodo_pago m ON m.id_metodo_pago = p.fk_metodo
			LEFT JOIN colonia z ON z.id = u.coloniafk LEFT JOIN cliente c ON c.id = p.fk_cliente
			WHERE COALESCE(u.fk_idempresa, z.fk_idempresa) = ? AND p.fecha_pago BETWEEN ? AND ? AND `+donde+`
			ORDER BY p.fecha_pago, p.hora, p.id_pago`, args); err != nil {
			return nil, err
		}
	}
	for _, c := range []string{instalacion, servicioTec} {
		if !pedidas[c] {
			continue
		}
		donde, args := g.filtro(responsable)
		args = append([]any{e.Empresa, c, desde, fin}, args...)
		if err := leerFilas(`SELECT p.categoria, p.id_pago, COALESCE(CONCAT(TRIM(u.nombre), ' ', TRIM(u.apellido)), CONCAT(k.nombre, ' ', k.apellidos), ''), COALESCE(cu.comentario, ck.comentario, ''),
				DATE_FORMAT(p.fecha, '%Y-%m-%d'), DATE_FORMAT(p.fecha, '%H:%i:%s'), p.concepto, m.id_metodo_pago, m.nombre_metodo_pago, p.monto, CONCAT(c.nombre, ' ', c.apellidos),
				`+puesto+`, CONCAT('emp:', c.id), NULL, p.referencia, IF(p.recibido_tecnicofk IS NULL, NULL, p.recibio)
			FROM pago_adicional p JOIN metodo_pago m ON m.id_metodo_pago = p.metodofk JOIN cliente c ON c.id = `+responsable+`
			LEFT JOIN usuario u ON u.id_usuario = p.usuariofk LEFT JOIN colonia cu ON cu.id = u.coloniafk
			LEFT JOIN solicitud_contrato k ON k.id_solicitud = p.solicitudfk LEFT JOIN colonia ck ON ck.id = k.coloniafk
			WHERE p.fk_idempresa = ? AND p.categoria = ? AND p.estado <> 'CANCELADO' AND p.fecha >= ? AND p.fecha < ? AND `+donde+`
			ORDER BY p.fecha, p.id_pago`, args); err != nil {
			return nil, err
		}
	}

	res := sumarCorte(movs, pedidas)
	res["movimientos"] = movs
	// Los gastos salen de la caja completa: solo se restan cuando el corte incluye todas las categorías.
	res["completo"] = len(pedidas) == len(ordenCategorias)
	donde, args := g.filtro("x.id_colaborador")
	var gastos dinero
	err = s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(x.monto), 0) FROM gasto x WHERE x.estatus = 1 AND x.fk_empresa = ? AND x.fecha BETWEEN ? AND ? AND `+donde,
		append([]any{e.Empresa, desde.Format("2006-01-02"), fin.AddDate(0, 0, -1).Format("2006-01-02")}, args...)...).Scan(&gastos)
	res["gastos"] = gastos
	return res, err
}

// sumarCorte agrupa por categoría, responsable y método. Suma centavos enteros.
func sumarCorte(movs []movimiento, pedidas map[string]bool) map[string]any {
	type indice struct{ responsables, metodos map[string]*sumaCorte }
	nuevo := func() indice { return indice{map[string]*sumaCorte{}, map[string]*sumaCorte{}} }
	sumar := func(m map[string]*sumaCorte, clave string, x movimiento, base sumaCorte) {
		if m[clave] == nil {
			m[clave] = &base
		}
		m[clave].Operaciones++
		m[clave].Total += x.Monto
	}
	lista := func(m map[string]*sumaCorte) []*sumaCorte {
		l := make([]*sumaCorte, 0, len(m))
		for _, v := range m {
			l = append(l, v)
		}
		sort.Slice(l, func(i, j int) bool {
			return l[i].Total > l[j].Total || (l[i].Total == l[j].Total && l[i].Nombre < l[j].Nombre)
		})
		return l
	}
	general, porCategoria := nuevo(), map[string]indice{}
	cuentas := map[string]*categoriaCorte{}
	for c := range pedidas {
		cuentas[c], porCategoria[c] = &categoriaCorte{Categoria: c}, nuevo()
	}
	var total, efectivo dinero
	for _, x := range movs {
		total += x.Monto
		if x.Efectivo {
			efectivo += x.Monto
		}
		c := cuentas[x.Categoria]
		c.Operaciones++
		c.Total += x.Monto
		for _, i := range []indice{general, porCategoria[x.Categoria]} {
			sumar(i.responsables, x.Persona, x, sumaCorte{Nombre: x.Responsable, Puesto: x.Puesto})
			sumar(i.metodos, strconv.FormatInt(x.idMetodo, 10), x, sumaCorte{Nombre: x.Metodo, Efectivo: x.Efectivo})
		}
	}
	categorias := []*categoriaCorte{}
	for _, c := range ordenCategorias {
		if k := cuentas[c]; k != nil {
			k.Responsables, k.Metodos = lista(porCategoria[c].responsables), lista(porCategoria[c].metodos)
			categorias = append(categorias, k)
		}
	}
	return map[string]any{"total": total, "efectivo": efectivo, "banco": total - efectivo, "operaciones": len(movs), "categorias": categorias,
		"responsables": lista(general.responsables), "metodos": lista(general.metodos)}
}

// ---- Finanzas del cliente ----

type cuenta struct {
	Cargado dinero `json:"cargado"`
	Pagado  dinero `json:"pagado"`
	Saldo   dinero `json:"saldo"`
	Cargos  int    `json:"cargos"`
}

// finanzasCliente resume lo que debe, separado por categoría. El adeudo de mensualidades puede ser negativo: es saldo a favor.
func (s *servidor) finanzasCliente(_ http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	id, err := idRuta(r)
	if err != nil {
		return nil, err
	}
	if ok, err := clienteAlcanzable(r.Context(), s.db, e, id); err != nil || !ok {
		return nil, mezclar(err, errSinCliente)
	}
	var adeudo dinero
	if err := s.db.QueryRowContext(r.Context(), `SELECT adeudo FROM usuario WHERE id_usuario = ?`, id).Scan(&adeudo); err != nil {
		return nil, err
	}
	cuentas := map[string]*cuenta{instalacion: {}, servicioTec: {}}
	filas, err := s.db.QueryContext(r.Context(), `SELECT categoria, SUM(total), SUM(pagado), SUM(saldo), COUNT(*) FROM cargo WHERE usuariofk = ? AND fk_idempresa = ? AND estado <> 'CANCELADO' GROUP BY categoria`, id, e.Empresa)
	if err != nil {
		return nil, err
	}
	defer filas.Close()
	for filas.Next() {
		var c string
		var k cuenta
		if err := filas.Scan(&c, &k.Cargado, &k.Pagado, &k.Saldo, &k.Cargos); err != nil {
			return nil, err
		}
		cuentas[c] = &k
	}
	debe := max(adeudo, 0) + cuentas[instalacion].Saldo + cuentas[servicioTec].Saldo
	return map[string]any{"mensualidades": adeudo, "instalaciones": cuentas[instalacion], "tecnicos": cuentas[servicioTec], "total": debe}, filas.Err()
}

func mezclar(err, siNo error) error {
	if err != nil {
		return err
	}
	return siNo
}

const porPaginaCliente = 10

// cargosCliente lista los cargos de una categoría con su desglose y sus pagos, por páginas.
func (s *servidor) cargosCliente(_ http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	id, err := idRuta(r)
	if err != nil {
		return nil, err
	}
	q := r.URL.Query()
	categoria := q.Get("categoria")
	if categoria != instalacion && categoria != servicioTec {
		return nil, fallo(http.StatusBadRequest, "La categoría no es válida.")
	}
	if ok, err := clienteAlcanzable(r.Context(), s.db, e, id); err != nil || !ok {
		return nil, mezclar(err, errSinCliente)
	}
	donde, args := `WHERE g.usuariofk = ? AND g.fk_idempresa = ? AND g.categoria = ?`, []any{id, e.Empresa, categoria}
	if q.Get("pendientes") == "1" {
		donde += ` AND g.saldo > 0`
	}
	var total int
	if err := s.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM cargo g `+donde, args...).Scan(&total); err != nil {
		return nil, err
	}
	pagina, _ := strconv.Atoi(q.Get("pagina"))
	lista, err := s.buscarCargos(r.Context(), donde+` ORDER BY g.id_cargo DESC LIMIT ? OFFSET ?`, append(args, porPaginaCliente, max(pagina, 0)*porPaginaCliente)...)
	if err != nil {
		return nil, err
	}
	for _, g := range lista {
		if g.Pagos, err = s.buscarPagos(r.Context(), `JOIN pago_adicional_cargo z ON z.pagofk = p.id_pago WHERE z.cargofk = ? ORDER BY p.id_pago`, g.ID); err != nil {
			return nil, err
		}
	}
	return map[string]any{"total": total, "porPagina": porPaginaCliente, "cargos": lista}, nil
}

// ---- Historial de reportes del cliente ----

type filaReporte struct {
	ID        int64      `json:"id"`
	Creado    time.Time  `json:"creado"`
	Fallo     string     `json:"fallo"`
	Tecnico   *string    `json:"tecnico"`
	Estado    string     `json:"estado"`
	Cerrado   *time.Time `json:"cerrado"`
	Costo     *dinero    `json:"costo"`
	Pagado    *dinero    `json:"pagado"`
	Saldo     *dinero    `json:"saldo"`
	Garantia  bool       `json:"garantia"`
	Cobro     string     `json:"cobro"` // Estado del cargo, ABIERTO, o SIN_INFORMACION en los cerrados antes de este módulo.
	Trabajos  *string    `json:"trabajos"`
	IDTecnico *int64     `json:"idTecnico"`
}

func (s *servidor) historialReportes(_ http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	id, err := idRuta(r)
	if err != nil {
		return nil, err
	}
	if ok, err := clienteAlcanzable(r.Context(), s.db, e, id); err != nil || !ok {
		return nil, mezclar(err, errSinCliente)
	}
	q := r.URL.Query()
	const tablas = ` FROM ticket k LEFT JOIN tipo_fallo f ON f.id_tipo_fallo = k.tipo_fallofk LEFT JOIN tecnico t ON t.id_tecnico = k.tecnicofk LEFT JOIN cargo g ON g.ticketfk = k.id_ticket`
	const cobro = `COALESCE(g.estado, IF(k.estado = 'CERRADO', 'SIN_INFORMACION', 'ABIERTO'))`
	const trabajos = `(SELECT GROUP_CONCAT(d.concepto ORDER BY d.id SEPARATOR ', ') FROM cargo_detalle d WHERE d.cargofk = g.id_cargo)`
	propio := ` WHERE k.usuariofk = ? AND k.fk_idempresa = ?`
	donde, args := propio, []any{id, e.Empresa}
	if q.Get("desde") != "" || q.Get("hasta") != "" {
		if q.Get("desde") == "" {
			q.Set("desde", "2000-01-01")
		}
		if q.Get("hasta") == "" {
			q.Set("hasta", "2100-12-31")
		}
		r.URL.RawQuery = q.Encode()
		desde, fin, err := s.rango(r)
		if err != nil {
			return nil, err
		}
		donde, args = donde+` AND k.fecha_creacion >= ? AND k.fecha_creacion < ?`, append(args, desde, fin)
	}
	switch v := q.Get("estado"); v {
	case "":
	case "abiertos":
		donde += ` AND k.estado <> 'CERRADO'`
	default:
		donde, args = donde+` AND k.estado = ?`, append(args, v)
	}
	if v := q.Get("tecnico"); v != "" {
		donde, args = donde+` AND k.tecnicofk = ?`, append(args, v)
	}
	switch v := q.Get("cobro"); v {
	case "":
	case "DEBE":
		donde += ` AND g.saldo > 0`
	default:
		donde, args = donde+` AND `+cobro+` = ?`, append(args, v)
	}
	switch q.Get("garantia") {
	case "si":
		donde += ` AND g.es_garantia = 1`
	case "no":
		donde += ` AND g.es_garantia = 0`
	}
	if b := strings.TrimSpace(q.Get("buscar")); b != "" {
		patron := "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(b) + "%"
		numero, _ := strconv.ParseInt(strings.TrimLeft(b, "#0"), 10, 64)
		donde += ` AND (k.id_ticket = ? OR ` + textoFallo + ` LIKE ? OR CONCAT(t.nombre, ' ', t.apellidos) LIKE ? OR k.solucion LIKE ? OR k.diagnostico LIKE ? OR ` + trabajos + ` LIKE ?)`
		args = append(args, numero, patron, patron, patron, patron, patron)
	}
	var total int
	if err := s.db.QueryRowContext(r.Context(), `SELECT COUNT(*)`+tablas+donde, args...).Scan(&total); err != nil {
		return nil, err
	}
	orden := map[string]string{"creado": "k.fecha_creacion", "cerrado": "k.fecha_cierre", "costo": "g.total", "saldo": "g.saldo", "tecnico": "6"}[q.Get("orden")]
	if orden == "" {
		orden = "k.id_ticket"
	}
	sentido := " DESC"
	if q.Get("sentido") == "asc" {
		sentido = " ASC"
	}
	tamano, _ := strconv.Atoi(q.Get("porPagina"))
	if tamano < 5 || tamano > 50 {
		tamano = porPaginaCliente
	}
	pagina, _ := strconv.Atoi(q.Get("pagina"))
	filas, err := s.db.QueryContext(r.Context(), `SELECT k.id_ticket, k.fecha_creacion, `+textoFallo+`, k.estado, k.fecha_cierre, CONCAT(t.nombre, ' ', t.apellidos), k.tecnicofk,
			g.total, g.pagado, g.saldo, COALESCE(g.es_garantia, 0), `+cobro+`, `+trabajos+tablas+donde+` ORDER BY `+orden+sentido+`, k.id_ticket DESC LIMIT ? OFFSET ?`,
		append(args, tamano, max(pagina, 0)*tamano)...)
	if err != nil {
		return nil, err
	}
	defer filas.Close()
	lista := []filaReporte{}
	for filas.Next() {
		var f filaReporte
		if err := filas.Scan(&f.ID, &f.Creado, &f.Fallo, &f.Estado, &f.Cerrado, &f.Tecnico, &f.IDTecnico, &f.Costo, &f.Pagado, &f.Saldo, &f.Garantia, &f.Cobro, &f.Trabajos); err != nil {
			return nil, err
		}
		lista = append(lista, f)
	}
	if err := filas.Err(); err != nil {
		return nil, err
	}
	tecnicos, err := s.opciones(r.Context(), `SELECT DISTINCT t.id_tecnico, CONCAT(t.nombre, ' ', t.apellidos) FROM ticket k JOIN tecnico t ON t.id_tecnico = k.tecnicofk`+propio+` ORDER BY 2`, id, e.Empresa)
	if err != nil {
		return nil, err
	}
	var todos, abiertos int
	err = s.db.QueryRowContext(r.Context(), `SELECT COUNT(*), COALESCE(SUM(k.estado <> 'CERRADO'), 0) FROM ticket k`+propio, id, e.Empresa).Scan(&todos, &abiertos)
	return map[string]any{"total": total, "porPagina": tamano, "reportes": lista, "tecnicos": tecnicos, "todos": todos, "abiertos": abiertos}, err
}

// ---- Comprobantes ----

type membrete struct {
	Nombre string  `json:"nombre"`
	Logo   *string `json:"logo"`
}

func (s *servidor) membrete(ctx context.Context, empresa int64) (m membrete, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT nombre_empresa, url_logo FROM empresa WHERE id_empresa = ?`, empresa).Scan(&m.Nombre, &m.Logo)
	return m, err
}

// atencionPersonal y atencionTecnico: comprobante de la visita, exista o no un pago.
func (s *servidor) atencionPersonal(_ http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	k, err := s.fichaPersonal(r, e)
	if err != nil {
		return nil, err
	}
	return s.comprobanteAtencion(r, e.Empresa, k)
}

func (s *servidor) atencionTecnico(_ http.ResponseWriter, r *http.Request, t tecnico) (any, error) {
	k, err := s.fichaTecnicoTicket(r, t)
	if err != nil {
		return nil, err
	}
	return s.comprobanteAtencion(r, t.Empresa, k)
}

func (s *servidor) comprobanteAtencion(r *http.Request, empresa int64, k ticket) (any, error) {
	if k.Estado != "CERRADO" {
		return nil, fallo(http.StatusConflict, "El comprobante se genera al cerrar el reporte.")
	}
	if !k.VeCobro {
		return nil, errSinPermisoCobro
	}
	m, err := s.membrete(r.Context(), empresa)
	return map[string]any{"empresa": m, "reporte": k, "impreso": s.ahora()}, err
}

var errSinPermisoCobro = fallo(http.StatusForbidden, "No puedes consultar los cobros de ese cliente.")

type aplicado struct {
	IDCargo   int64  `json:"idCargo"`
	Conceptos string `json:"conceptos"`
	IDTicket  *int64 `json:"idTicket"`
	Monto     dinero `json:"monto"`
}

func (s *servidor) comprobantePago(ctx context.Context, empresa int64, donde string, args ...any) (any, error) {
	lista, err := s.buscarPagos(ctx, donde, args...)
	if err != nil {
		return nil, err
	}
	if len(lista) == 0 {
		return nil, errSinPago
	}
	p := lista[0]
	filas, err := s.db.QueryContext(ctx, `SELECT z.cargofk, g.ticketfk, z.monto, COALESCE((SELECT GROUP_CONCAT(d.concepto ORDER BY d.id SEPARATOR ', ') FROM cargo_detalle d WHERE d.cargofk = g.id_cargo), '')
		FROM pago_adicional_cargo z JOIN cargo g ON g.id_cargo = z.cargofk WHERE z.pagofk = ? ORDER BY z.cargofk`, p.ID)
	if err != nil {
		return nil, err
	}
	defer filas.Close()
	partes := []aplicado{}
	for filas.Next() {
		var x aplicado
		if err := filas.Scan(&x.IDCargo, &x.IDTicket, &x.Monto, &x.Conceptos); err != nil {
			return nil, err
		}
		partes = append(partes, x)
	}
	if err := filas.Err(); err != nil {
		return nil, err
	}
	m, err := s.membrete(ctx, empresa)
	return map[string]any{"empresa": m, "pago": p, "saldoNuevo": p.Anterior - p.Monto, "aplicado": partes}, err
}

func (s *servidor) pagoPersonal(_ http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	id, err := idRuta(r)
	if err != nil {
		return nil, err
	}
	// Lo ve quien puede ver al cliente, quien lo recibió (o su jefe) y quien levantó el contrato.
	g, err := s.gente(r.Context(), e, "todo")
	if err != nil {
		return nil, err
	}
	donde, args := g.filtro(responsable)
	var cliente sql.NullInt64
	var suyo bool
	err = s.db.QueryRowContext(r.Context(), `SELECT p.usuariofk, `+donde+` OR COALESCE((SELECT x.levantado_por = ? FROM solicitud_contrato x WHERE x.id_solicitud = p.solicitudfk), FALSE)
		FROM pago_adicional p WHERE p.id_pago = ? AND p.fk_idempresa = ?`, append(append([]any{}, args...), e.ID, id, e.Empresa)...).Scan(&cliente, &suyo)
	if err == sql.ErrNoRows {
		return nil, errSinPago
	}
	if err != nil {
		return nil, err
	}
	if !suyo && cliente.Valid {
		if suyo, err = clienteAlcanzable(r.Context(), s.db, e, cliente.Int64); err != nil {
			return nil, err
		}
	}
	if !suyo {
		return nil, errSinPago
	}
	return s.comprobantePago(r.Context(), e.Empresa, `WHERE p.id_pago = ?`, id)
}

func (s *servidor) pagoTecnico(_ http.ResponseWriter, r *http.Request, t tecnico) (any, error) {
	id, err := idRuta(r)
	if err != nil {
		return nil, err
	}
	return s.comprobantePago(r.Context(), t.Empresa, `WHERE p.id_pago = ? AND p.recibido_tecnicofk = ?`, id, t.ID)
}
