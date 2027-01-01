package main

import (
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"strings"
)

// Panel del dueño: sus administradores, las zonas que atienden y el personal que tienen a su cargo.

type integrante struct {
	ID     int64  `json:"id"`
	Nombre string `json:"nombre"`
	Activo bool   `json:"activo"`
}

type administrador struct {
	ID             int64         `json:"id"`
	Nombre         string        `json:"nombre"`
	Apellidos      string        `json:"apellidos"`
	NumeroEmpleado string        `json:"numeroEmpleado"`
	Activo         bool          `json:"activo"`
	EditaCargos    bool          `json:"editaCargos"`
	Zonas          []relacion    `json:"zonas"`
	Cobradores     []*integrante `json:"cobradores"`
	Tecnicos       []*integrante `json:"tecnicos"`
}

func (s *servidor) listarAdministradores(_ http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	ctx := r.Context()
	filas, err := s.db.QueryContext(ctx, `SELECT id, nombre, apellidos, numero_empleado, COALESCE(activo, 0) <> 1, edita_cargos FROM cliente
		WHERE fk_idempresa = ? AND puestofk = 1 ORDER BY COALESCE(activo, 0) = 1, nombre, apellidos, id`, e.Empresa)
	if err != nil {
		return nil, err
	}
	defer filas.Close()
	lista, porID := []*administrador{}, map[int64]*administrador{}
	for filas.Next() {
		a := &administrador{Zonas: []relacion{}, Cobradores: []*integrante{}, Tecnicos: []*integrante{}}
		if err := filas.Scan(&a.ID, &a.Nombre, &a.Apellidos, &a.NumeroEmpleado, &a.Activo, &a.EditaCargos); err != nil {
			return nil, err
		}
		lista, porID[a.ID] = append(lista, a), a
	}
	if err := filas.Err(); err != nil {
		return nil, err
	}
	zonas, err := s.db.QueryContext(ctx, `SELECT ac.clientefk, ac.id, c.id, c.comentario FROM administrador_colonia ac JOIN colonia c ON c.id = ac.coloniafk
		JOIN cliente p ON p.id = ac.clientefk WHERE p.fk_idempresa = ? AND p.puestofk = 1 ORDER BY c.comentario, ac.id`, e.Empresa)
	if err != nil {
		return nil, err
	}
	defer zonas.Close()
	for zonas.Next() {
		var jefe int64
		var z relacion
		if err := zonas.Scan(&jefe, &z.ID, &z.Colonia.ID, &z.Colonia.Nombre); err != nil {
			return nil, err
		}
		porID[jefe].Zonas = append(porID[jefe].Zonas, z)
	}
	if err := zonas.Err(); err != nil {
		return nil, err
	}
	gente, err := s.db.QueryContext(ctx, `SELECT 'c', administrador_fk, id, CONCAT(nombre, ' ', apellidos), COALESCE(activo, 0) <> 1 FROM cliente WHERE fk_idempresa = ? AND puestofk = 2 AND administrador_fk IS NOT NULL
		UNION ALL SELECT 't', administrador_fk, id_tecnico, CONCAT(nombre, ' ', apellidos), activo FROM tecnico WHERE fk_idempresa = ? ORDER BY 5 DESC, 4`, e.Empresa, e.Empresa)
	if err != nil {
		return nil, err
	}
	defer gente.Close()
	for gente.Next() {
		var tipo string
		var jefe int64
		p := &integrante{}
		if err := gente.Scan(&tipo, &jefe, &p.ID, &p.Nombre, &p.Activo); err != nil {
			return nil, err
		}
		if a := porID[jefe]; a == nil {
			continue
		} else if tipo == "c" {
			a.Cobradores = append(a.Cobradores, p)
		} else {
			a.Tecnicos = append(a.Tecnicos, p)
		}
	}
	if err := gente.Err(); err != nil {
		return nil, err
	}
	colonias, err := s.coloniasEmpresa(ctx, e.Empresa)
	return map[string]any{"administradores": lista, "colonias": colonias}, err
}

type datosAdministrador struct {
	Nombre, Apellidos, NumeroEmpleado, Contrasena string
	EditaCargos                                   *bool
}

func (d *datosAdministrador) validar(nuevo bool) error {
	for _, c := range []*string{&d.Nombre, &d.Apellidos, &d.NumeroEmpleado} {
		*c = strings.TrimSpace(*c)
	}
	switch {
	case largo(d.Nombre) < 3 || largo(d.Nombre) > 100:
		return fallo(http.StatusBadRequest, "El nombre debe tener entre 3 y 100 letras.")
	case d.Apellidos == "" || largo(d.Apellidos) > 150:
		return fallo(http.StatusBadRequest, "Escribe los apellidos.")
	case d.NumeroEmpleado == "" || largo(d.NumeroEmpleado) > 60:
		return fallo(http.StatusBadRequest, "Escribe el número de empleado.")
	case (nuevo || d.Contrasena != "") && (largo(d.Contrasena) < 6 || largo(d.Contrasena) > 100):
		return fallo(http.StatusBadRequest, "La contraseña debe tener al menos 6 caracteres.")
	}
	return nil
}

var (
	errSinAdministrador = fallo(http.StatusNotFound, "No encontramos a ese administrador.")
	errNumeroRepetido   = fallo(http.StatusConflict, "Ya existe un empleado con ese número.")
)

func (s *servidor) crearAdministrador(w http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	return s.guardarAdministrador(w, r, e, 0)
}

func (s *servidor) editarAdministrador(w http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	id, err := idRuta(r)
	if err != nil {
		return nil, err
	}
	return s.guardarAdministrador(w, r, e, id)
}

// guardarAdministrador también cambia la contraseña. Al cambiarla, las sesiones abiertas dejan de servir.
func (s *servidor) guardarAdministrador(w http.ResponseWriter, r *http.Request, e empleado, id int64) (any, error) {
	var d datosAdministrador
	if err := leer(w, r, &d); err != nil {
		return nil, err
	}
	if err := d.validar(id == 0); err != nil {
		return nil, err
	}
	ctx, ahora := r.Context(), s.ahora()
	err := s.transaccion(ctx, func(tx *sql.Tx) error {
		actual := ""
		if id > 0 {
			err := tx.QueryRowContext(ctx, `SELECT numero_empleado FROM cliente WHERE id = ? AND puestofk = 1 AND fk_idempresa = ? FOR UPDATE`, id, e.Empresa).Scan(&actual)
			if errors.Is(err, sql.ErrNoRows) {
				return errSinAdministrador
			}
			if err != nil {
				return err
			}
		}
		// El número solo se compara si cambia: así un repetido antiguo no impide corregir otros datos.
		if actual != d.NumeroEmpleado {
			var repetido bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM cliente WHERE numero_empleado = ? AND id <> ?)`, d.NumeroEmpleado, id).Scan(&repetido); err != nil {
				return err
			} else if repetido {
				return errNumeroRepetido
			}
		}
		// La contraseña se guarda como la compara el inicio de sesión de leovisionTV-API.
		if id == 0 {
			res, err := tx.ExecContext(ctx, `INSERT INTO cliente (nombre, apellidos, numero_empleado, contrasena, puestofk, fk_idempresa, activo, editor, edita_cargos) VALUES (?, ?, ?, ?, 1, ?, 0, 0, COALESCE(?, 1))`,
				d.Nombre, d.Apellidos, d.NumeroEmpleado, d.Contrasena, e.Empresa, d.EditaCargos)
			if err != nil {
				return err
			}
			if id, err = res.LastInsertId(); err != nil {
				return err
			}
			return auditar(ctx, tx, e.actor(), "administrador", id, "crear", map[string]any{"nombre": d.Nombre + " " + d.Apellidos}, ahora)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE cliente SET nombre = ?, apellidos = ?, numero_empleado = ?, edita_cargos = COALESCE(?, edita_cargos), contrasena = IF(? = '', contrasena, ?) WHERE id = ?`,
			d.Nombre, d.Apellidos, d.NumeroEmpleado, d.EditaCargos, d.Contrasena, d.Contrasena, id); err != nil {
			return err
		}
		return auditar(ctx, tx, e.actor(), "administrador", id, "editar", map[string]any{"cambioContrasena": d.Contrasena != "", "editaCargos": d.EditaCargos}, ahora)
	})
	return map[string]int64{"id": id}, err
}

func (s *servidor) estadoAdministrador(w http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	id, activo, err := leerEstado(w, r)
	if err != nil {
		return nil, err
	}
	return s.ok(s.transaccion(r.Context(), func(tx *sql.Tx) error {
		res, err := tx.ExecContext(r.Context(), `UPDATE cliente SET activo = ? WHERE id = ? AND puestofk = 1 AND fk_idempresa = ?`, !activo, id, e.Empresa)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return errSinAdministrador
		}
		return auditar(r.Context(), tx, e.actor(), "administrador", id, "estado", map[string]any{"activo": activo}, s.ahora())
	}))
}

// permisoCargos: el dueño decide si ese administrador cambia los cargos adicionales o solo los consulta.
func (s *servidor) permisoCargos(w http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	id, edita, err := leerEstado(w, r)
	if err != nil {
		return nil, err
	}
	return s.ok(s.transaccion(r.Context(), func(tx *sql.Tx) error {
		res, err := tx.ExecContext(r.Context(), `UPDATE cliente SET edita_cargos = ? WHERE id = ? AND puestofk = 1 AND fk_idempresa = ?`, edita, id, e.Empresa)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return errSinAdministrador
		}
		return auditar(r.Context(), tx, e.actor(), "administrador", id, "permiso_cargos", map[string]any{"edita": edita}, s.ahora())
	}))
}

// zonasAdministrador agrega varias zonas de una vez. Las que ya tenía se ignoran.
func (s *servidor) zonasAdministrador(w http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	id, err := idRuta(r)
	if err != nil {
		return nil, err
	}
	var d struct{ IdsColonia []int64 }
	if err := leer(w, r, &d); err != nil {
		return nil, err
	}
	ids := unicos(d.IdsColonia)
	if len(ids) == 0 || len(ids) > 500 {
		return nil, fallo(http.StatusBadRequest, "Elige al menos una zona.")
	}
	args := []any{id, e.Empresa}
	for _, c := range ids {
		args = append(args, c)
	}
	return s.ok(s.transaccion(r.Context(), func(tx *sql.Tx) error {
		var existe int64
		if err := tx.QueryRowContext(r.Context(), `SELECT id FROM cliente WHERE id = ? AND puestofk = 1 AND fk_idempresa = ? FOR UPDATE`, id, e.Empresa).Scan(&existe); err != nil {
			return mezclarVacio(err, errSinAdministrador)
		}
		_, err := tx.ExecContext(r.Context(), `INSERT INTO administrador_colonia (clientefk, coloniafk) SELECT ?, c.id FROM colonia c WHERE c.fk_idempresa = ? AND c.id IN (`+signos(len(ids))+`)
			AND NOT EXISTS (SELECT 1 FROM (SELECT coloniafk FROM administrador_colonia WHERE clientefk = ?) x WHERE x.coloniafk = c.id)`, append(args, id)...)
		return err
	}))
}

// mezclarVacio cambia "sin filas" por un mensaje para el usuario.
func mezclarVacio(err, siNo error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return siNo
	}
	return err
}

func (s *servidor) quitarZona(_ http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	id, err := idRuta(r)
	if err != nil {
		return nil, err
	}
	res, err := s.db.ExecContext(r.Context(), `DELETE ac FROM administrador_colonia ac JOIN cliente p ON p.id = ac.clientefk WHERE ac.id = ? AND p.puestofk = 1 AND p.fk_idempresa = ?`, id, e.Empresa)
	return confirmar(res, err, "Esa zona ya no está asignada.")
}

// migrarPersonal pasa cobradores, técnicos y, si se pide, las zonas de un administrador a otro. Todo o nada.
// Los trabajos abiertos, los cobros y el historial de cada persona se quedan con ella.
func (s *servidor) migrarPersonal(w http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	origen, err := idRuta(r)
	if err != nil {
		return nil, err
	}
	var d struct {
		IdDestino            int64
		Cobradores, Tecnicos []int64
		Zonas                bool
	}
	if err := leer(w, r, &d); err != nil {
		return nil, err
	}
	d.Cobradores, d.Tecnicos = unicos(d.Cobradores), unicos(d.Tecnicos)
	switch {
	case d.IdDestino == origen:
		return nil, fallo(http.StatusBadRequest, "Elige a otro administrador.")
	case len(d.Cobradores)+len(d.Tecnicos) == 0 && !d.Zonas:
		return nil, fallo(http.StatusBadRequest, "Elige a quién vas a pasar.")
	}
	ctx, ahora := r.Context(), s.ahora()
	movidas := []int64{}
	err = s.transaccion(ctx, func(tx *sql.Tx) error {
		// Se apartan los dos, siempre en el mismo orden, para que dos migraciones no se crucen.
		filas, err := tx.QueryContext(ctx, `SELECT id, COALESCE(activo, 0) <> 1 FROM cliente WHERE id IN (?, ?) AND puestofk = 1 AND fk_idempresa = ? ORDER BY id FOR UPDATE`, origen, d.IdDestino, e.Empresa)
		if err != nil {
			return err
		}
		activos := map[int64]bool{}
		for filas.Next() {
			var id int64
			var activo bool
			if err := filas.Scan(&id, &activo); err != nil {
				filas.Close()
				return err
			}
			activos[id] = activo
		}
		filas.Close()
		if err := filas.Err(); err != nil {
			return err
		}
		if len(activos) != 2 {
			return errSinAdministrador
		}
		if !activos[d.IdDestino] {
			return fallo(http.StatusConflict, "Ese administrador está dado de baja. Reactívalo o elige a otro.")
		}
		mover := func(consulta string, ids []int64) error {
			if len(ids) == 0 {
				return nil
			}
			args := []any{d.IdDestino, origen, e.Empresa}
			for _, id := range ids {
				args = append(args, id)
			}
			res, err := tx.ExecContext(ctx, consulta+` IN (`+signos(len(ids))+`)`, args...)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); int(n) != len(ids) {
				return fallo(http.StatusConflict, "Alguien de la lista ya no está con ese administrador. Actualiza y vuelve a intentar.")
			}
			return nil
		}
		if err := mover(`UPDATE cliente SET administrador_fk = ? WHERE administrador_fk = ? AND puestofk = 2 AND fk_idempresa = ? AND id`, d.Cobradores); err != nil {
			return err
		}
		if err := mover(`UPDATE tecnico SET administrador_fk = ? WHERE administrador_fk = ? AND fk_idempresa = ? AND id_tecnico`, d.Tecnicos); err != nil {
			return err
		}
		if d.Zonas {
			tiene := func(jefe int64) (ids []int64, err error) {
				z, err := tx.QueryContext(ctx, `SELECT DISTINCT coloniafk FROM administrador_colonia WHERE clientefk = ? ORDER BY coloniafk`, jefe)
				if err != nil {
					return nil, err
				}
				defer z.Close()
				for z.Next() {
					var id int64
					if err := z.Scan(&id); err != nil {
						return nil, err
					}
					ids = append(ids, id)
				}
				return ids, z.Err()
			}
			suyas, err := tiene(origen)
			if err != nil {
				return err
			}
			yaTiene, err := tiene(d.IdDestino)
			if err != nil {
				return err
			}
			for _, c := range suyas {
				if !slices.Contains(yaTiene, c) {
					if _, err := tx.ExecContext(ctx, `INSERT INTO administrador_colonia (clientefk, coloniafk) VALUES (?, ?)`, d.IdDestino, c); err != nil {
						return err
					}
				}
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM administrador_colonia WHERE clientefk = ?`, origen); err != nil {
				return err
			}
			movidas = suyas
		}
		// Queda anotado quién se movió y qué zonas pasaron, por si hay que regresarlo.
		return auditar(ctx, tx, e.actor(), "administrador", origen, "migrar", map[string]any{"destino": d.IdDestino, "cobradores": d.Cobradores, "tecnicos": d.Tecnicos, "zonas": movidas}, ahora)
	})
	return map[string]int{"cobradores": len(d.Cobradores), "tecnicos": len(d.Tecnicos), "zonas": len(movidas)}, err
}

// ---- Estados de cliente ----

type estadoCliente struct {
	ID       int64  `json:"id"`
	Nombre   string `json:"nombre"`
	Uso      string `json:"uso"` // activo, adeudo o corte cuando el sistema lo asigna solo. Vacío: se pone a mano.
	Clientes int    `json:"clientes"`
}

func (s *servidor) estadosCliente(_ http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	filas, err := s.db.QueryContext(r.Context(), `SELECT x.id_estado_usuario, x.descripcion,
			CASE x.id_estado_usuario WHEN m.fk_estado_activo THEN 'activo' WHEN m.fk_estado_adeudo THEN 'adeudo' WHEN m.fk_estadocorte THEN 'corte' ELSE '' END AS uso, COUNT(u.id_usuario)
		FROM estado_usuario x JOIN empresa m ON m.id_empresa = x.fk_idempresa LEFT JOIN usuario u ON u.estado_usuariofk = x.id_estado_usuario AND u.fk_idempresa = x.fk_idempresa
		WHERE x.fk_idempresa = ? GROUP BY x.id_estado_usuario, x.descripcion, uso ORDER BY uso = '', x.id_estado_usuario`, e.Empresa)
	if err != nil {
		return nil, err
	}
	defer filas.Close()
	lista := []estadoCliente{}
	for filas.Next() {
		var x estadoCliente
		if err := filas.Scan(&x.ID, &x.Nombre, &x.Uso, &x.Clientes); err != nil {
			return nil, err
		}
		lista = append(lista, x)
	}
	return lista, filas.Err()
}

func (s *servidor) guardarEstadoCliente(w http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	var d struct{ Nombre string }
	if err := leer(w, r, &d); err != nil {
		return nil, err
	}
	if d.Nombre = strings.TrimSpace(d.Nombre); largo(d.Nombre) < 3 || largo(d.Nombre) > 40 {
		return nil, fallo(http.StatusBadRequest, "El nombre debe tener entre 3 y 40 letras.")
	}
	var id int64
	if r.PathValue("id") != "" {
		var err error
		if id, err = idRuta(r); err != nil {
			return nil, err
		}
	}
	return s.ok(s.transaccion(r.Context(), func(tx *sql.Tx) error {
		// Aparta la empresa: dos altas iguales al mismo tiempo se forman.
		var x int64
		if err := tx.QueryRowContext(r.Context(), `SELECT id_empresa FROM empresa WHERE id_empresa = ? FOR UPDATE`, e.Empresa).Scan(&x); err != nil {
			return err
		}
		var repetido bool
		if err := tx.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM estado_usuario WHERE fk_idempresa = ? AND descripcion = ? AND id_estado_usuario <> ?)`, e.Empresa, d.Nombre, id).Scan(&repetido); err != nil {
			return err
		} else if repetido {
			return fallo(http.StatusConflict, "Ya tienes un estado con ese nombre.")
		}
		if id == 0 {
			_, err := tx.ExecContext(r.Context(), `INSERT INTO estado_usuario (fk_idempresa, descripcion) VALUES (?, ?)`, e.Empresa, d.Nombre)
			return err
		}
		res, err := tx.ExecContext(r.Context(), `UPDATE estado_usuario SET descripcion = ? WHERE id_estado_usuario = ? AND fk_idempresa = ?`, d.Nombre, id, e.Empresa)
		if err == nil {
			if n, _ := res.RowsAffected(); n == 0 {
				err = fallo(http.StatusNotFound, "No encontramos ese estado.")
			}
		}
		return err
	}))
}
