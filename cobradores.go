package main

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"
)

// En la tabla cliente, activo = 0 significa activo y 1 significa dado de baja.

type cobrador struct {
	ID             int64    `json:"id"`
	Nombre         string   `json:"nombre"`
	Apellidos      string   `json:"apellidos"`
	NumeroEmpleado string   `json:"numeroEmpleado"`
	Activo         bool     `json:"activo"`
	Editor         bool     `json:"editor"`
	AsignaTecnico  bool     `json:"asignaTecnico"`
	Colonias       []string `json:"colonias"`
}

const cobradorPropio = `id = ? AND puestofk = 2 AND administrador_fk = ? AND fk_idempresa = ?`

// miCuenta confirma que la sesión sigue vigente y si puede asignar técnicos.
func (s *servidor) miCuenta(_ http.ResponseWriter, _ *http.Request, e empleado) (any, error) {
	return map[string]bool{"asignaTecnico": e.Asigna, "editaCargos": e.EditaCargos}, nil
}

func (s *servidor) listarCobradores(_ http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	filas, err := s.db.QueryContext(r.Context(), `SELECT p.id, p.nombre, p.apellidos, p.numero_empleado, COALESCE(p.activo, 0) <> 1,
			COALESCE(p.editor, 0) = 1, p.asigna_tecnico = 1, c.comentario
		FROM cliente p
		LEFT JOIN cliente_colonias cc ON cc.clientefk = p.id
		LEFT JOIN colonia c ON c.id = cc.coloniafk
		WHERE p.administrador_fk = ? AND p.fk_idempresa = ? AND p.puestofk = 2
		ORDER BY COALESCE(p.activo, 0) = 1, p.nombre, p.apellidos, p.id, c.comentario`, e.ID, e.Empresa)
	if err != nil {
		return nil, err
	}
	defer filas.Close()
	lista := []*cobrador{}
	for filas.Next() {
		c := &cobrador{Colonias: []string{}}
		var nombreCol sql.NullString
		if err := filas.Scan(&c.ID, &c.Nombre, &c.Apellidos, &c.NumeroEmpleado, &c.Activo, &c.Editor, &c.AsignaTecnico, &nombreCol); err != nil {
			return nil, err
		}
		if n := len(lista); n > 0 && lista[n-1].ID == c.ID {
			c = lista[n-1]
		} else {
			lista = append(lista, c)
		}
		if nombreCol.Valid {
			c.Colonias = append(c.Colonias, nombreCol.String)
		}
	}
	return lista, filas.Err()
}

func (s *servidor) editarCobrador(w http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	id, err := idRuta(r)
	if err != nil {
		return nil, err
	}
	var d struct {
		Nombre, Apellidos, NumeroEmpleado, Contrasena string
		Editor, AsignaTecnico                         bool
	}
	if err := leer(w, r, &d); err != nil {
		return nil, err
	}
	d.Nombre, d.Apellidos, d.NumeroEmpleado = strings.TrimSpace(d.Nombre), strings.TrimSpace(d.Apellidos), strings.TrimSpace(d.NumeroEmpleado)
	switch {
	case utf8.RuneCountInString(d.Nombre) < 3 || utf8.RuneCountInString(d.Nombre) > 100:
		return nil, fallo(http.StatusBadRequest, "El nombre debe tener entre 3 y 100 letras.")
	case d.Apellidos == "" || utf8.RuneCountInString(d.Apellidos) > 150:
		return nil, fallo(http.StatusBadRequest, "Escribe los apellidos.")
	case d.NumeroEmpleado == "" || utf8.RuneCountInString(d.NumeroEmpleado) > 60:
		return nil, fallo(http.StatusBadRequest, "Escribe el número de empleado.")
	case d.Contrasena != "" && (utf8.RuneCountInString(d.Contrasena) < 6 || utf8.RuneCountInString(d.Contrasena) > 100):
		return nil, fallo(http.StatusBadRequest, "La contraseña debe tener al menos 6 caracteres.")
	}
	// El número solo se compara si cambia: así un repetido antiguo no impide corregir otros datos.
	var repetido bool
	err = s.db.QueryRowContext(r.Context(), `SELECT p.numero_empleado <> ? AND EXISTS(SELECT 1 FROM cliente o WHERE o.numero_empleado = ? AND o.id <> p.id)
		FROM cliente p WHERE p.id = ? AND p.puestofk = 2 AND p.administrador_fk = ? AND p.fk_idempresa = ?`,
		d.NumeroEmpleado, d.NumeroEmpleado, id, e.ID, e.Empresa).Scan(&repetido)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fallo(http.StatusNotFound, "No encontramos ese cobrador.")
	}
	if err != nil {
		return nil, err
	}
	if repetido {
		return nil, fallo(http.StatusConflict, "Ya existe un empleado con ese número.")
	}
	// La contraseña se guarda como la compara el inicio de sesión de leovisionTV-API.
	res, err := s.db.ExecContext(r.Context(), `UPDATE cliente SET nombre = ?, apellidos = ?, numero_empleado = ?, editor = ?, asigna_tecnico = ?,
			contrasena = IF(? = '', contrasena, ?) WHERE `+cobradorPropio,
		d.Nombre, d.Apellidos, d.NumeroEmpleado, d.Editor, d.AsignaTecnico, d.Contrasena, d.Contrasena, id, e.ID, e.Empresa)
	return confirmar(res, err, "No encontramos ese cobrador.")
}

// leerEstado recibe {"activo": true|false} para dar de baja o reactivar sin borrar nada.
func leerEstado(w http.ResponseWriter, r *http.Request) (int64, bool, error) {
	id, err := idRuta(r)
	if err != nil {
		return 0, false, err
	}
	var d struct{ Activo *bool }
	if err := leer(w, r, &d); err != nil {
		return 0, false, err
	}
	if d.Activo == nil {
		return 0, false, fallo(http.StatusBadRequest, "Indica si queda activo o dado de baja.")
	}
	return id, *d.Activo, nil
}

func (s *servidor) estadoCobrador(w http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	id, activo, err := leerEstado(w, r)
	if err != nil {
		return nil, err
	}
	res, err := s.db.ExecContext(r.Context(), `UPDATE cliente SET activo = ? WHERE `+cobradorPropio, !activo, id, e.ID, e.Empresa)
	return confirmar(res, err, "No encontramos ese cobrador.")
}

func (s *servidor) estadoTecnico(w http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	id, activo, err := leerEstado(w, r)
	if err != nil {
		return nil, err
	}
	res, err := s.db.ExecContext(r.Context(), `UPDATE tecnico SET activo = ? WHERE id_tecnico = ? AND `+tecnicoPropio, activo, id, e.Jefe, e.Jefe, e.Empresa)
	return confirmar(res, err, "No encontramos ese técnico.")
}

var errPermiso = fallo(http.StatusForbidden, "Tu administrador no te ha dado permiso para asignar técnicos.")

// tecnicosDisponibles lista los técnicos activos que se pueden elegir al levantar un reporte o contrato.
// Con ?cliente= solo aparecen los que atienden la colonia de ese cliente.
func (s *servidor) tecnicosDisponibles(_ http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	if !e.Asigna {
		return nil, errPermiso
	}
	donde, args := "", []any{e.Jefe, e.Jefe, e.Jefe, e.Empresa}
	if c := r.URL.Query().Get("cliente"); c != "" {
		donde = ` AND t.id_tecnico IN (SELECT z.tecnicofk FROM tecnico_colonia z JOIN usuario u ON u.coloniafk = z.coloniafk
			WHERE u.id_usuario = ? AND u.fk_idempresa = ?)`
		args = append(args, c, e.Empresa)
	}
	filas, err := s.db.QueryContext(r.Context(), `SELECT t.id_tecnico, CONCAT(t.nombre, ' ', t.apellidos),
			(SELECT COUNT(*) FROM ticket k WHERE k.tecnicofk = t.id_tecnico AND k.estado IN ('ASIGNADO','TOMADO','ATENDIENDO'))
			+ (SELECT COUNT(*) FROM solicitud_contrato k WHERE k.tecnicofk = t.id_tecnico AND `+contratoAbierto+`), tc.coloniafk, IF(? = -1, CONCAT(p.nombre, ' ', p.apellidos), NULL)
		FROM tecnico t JOIN cliente p ON p.id = t.administrador_fk LEFT JOIN tecnico_colonia tc ON tc.tecnicofk = t.id_tecnico
		WHERE t.activo = 1 AND (t.administrador_fk = ? OR ? = -1) AND t.fk_idempresa = ?`+donde+`
		ORDER BY 3, 2, 1`, args...)
	if err != nil {
		return nil, err
	}
	defer filas.Close()
	type opcion struct {
		ID       int64   `json:"id"`
		Nombre   string  `json:"nombre"`
		Abiertos int     `json:"abiertos"`
		Colonias []int64 `json:"colonias"`
		Jefe     *string `json:"administrador"` // Solo lo recibe el dueño, que ve a los de todos.
	}
	lista := []*opcion{}
	for filas.Next() {
		o := &opcion{Colonias: []int64{}}
		var col sql.NullInt64
		if err := filas.Scan(&o.ID, &o.Nombre, &o.Abiertos, &col, &o.Jefe); err != nil {
			return nil, err
		}
		if n := len(lista); n > 0 && lista[n-1].ID == o.ID {
			o = lista[n-1]
		} else {
			lista = append(lista, o)
		}
		if col.Valid {
			o.Colonias = append(o.Colonias, col.Int64)
		}
	}
	return lista, filas.Err()
}

// tecnicoApto: activo, del mismo administrador (el dueño, de cualquiera de su empresa) y, si se indica una colonia, que la atienda.
func tecnicoApto(ctx context.Context, tx *sql.Tx, e empleado, idTecnico, idColonia int64) (bool, error) {
	var apto bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tecnico t WHERE t.id_tecnico = ? AND t.activo = 1 AND (t.administrador_fk = ? OR ? = -1) AND t.fk_idempresa = ?
		AND (? = 0 OR EXISTS(SELECT 1 FROM tecnico_colonia tc WHERE tc.tecnicofk = t.id_tecnico AND tc.coloniafk = ?)))`,
		idTecnico, e.Jefe, e.Jefe, e.Empresa, idColonia, idColonia).Scan(&apto)
	return apto, err
}
