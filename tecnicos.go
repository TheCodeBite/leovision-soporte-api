package main

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/go-sql-driver/mysql"
)

type colonia struct {
	ID     int64  `json:"id"`
	Nombre string `json:"nombre"`
}

type relacion struct {
	ID      int64   `json:"id"`
	Colonia colonia `json:"colonia"`
}

type fichaTecnico struct {
	ID         int64      `json:"id"`
	Nombre     string     `json:"nombre"`
	Apellidos  string     `json:"apellidos"`
	Telefono   string     `json:"telefono"`
	Activo     bool       `json:"activo"`
	Cobra      bool       `json:"cobra"`
	Abiertos   int        `json:"abiertos"`
	Instalar   int        `json:"instalaciones"`
	Relaciones []relacion `json:"relaciones"`
	Jefe       colonia    `json:"administrador"` // id y nombre
}

// tecnicoPropio: los del administrador; el dueño manda sobre los de toda su empresa. Recibe: jefe, jefe, empresa.
const tecnicoPropio = `(administrador_fk = ? OR ? = -1) AND fk_idempresa = ?`

// normalizarTelefono deja solo los 10 dígitos nacionales; regresa "" si no es válido.
func normalizarTelefono(t string) string {
	var b strings.Builder
	for _, c := range t {
		if c >= '0' && c <= '9' {
			b.WriteRune(c)
		}
	}
	d := b.String()
	if len(d) == 13 && strings.HasPrefix(d, "521") {
		d = d[3:]
	} else if len(d) == 12 && strings.HasPrefix(d, "52") {
		d = d[2:]
	}
	if len(d) != 10 {
		return ""
	}
	return d
}

func duplicado(err error) bool {
	var e *mysql.MySQLError
	return errors.As(err, &e) && e.Number == 1062
}

func (s *servidor) listarTecnicos(_ http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	filas, err := s.db.QueryContext(r.Context(), `SELECT t.id_tecnico, t.nombre, t.apellidos, t.telefono, t.activo, t.cobra,
			(SELECT COUNT(*) FROM ticket k WHERE k.tecnicofk = t.id_tecnico AND k.estado IN ('ASIGNADO','TOMADO','ATENDIENDO')),
			(SELECT COUNT(*) FROM solicitud_contrato k WHERE k.tecnicofk = t.id_tecnico AND `+contratoAbierto+`),
			tc.id, c.id, c.comentario, p.id, CONCAT(p.nombre, ' ', p.apellidos)
		FROM tecnico t JOIN cliente p ON p.id = t.administrador_fk
		LEFT JOIN tecnico_colonia tc ON tc.tecnicofk = t.id_tecnico
		LEFT JOIN colonia c ON c.id = tc.coloniafk
		WHERE (t.administrador_fk = ? OR ? = -1) AND t.fk_idempresa = ?
		ORDER BY t.activo DESC, t.nombre, t.apellidos, t.id_tecnico, c.comentario`, e.Jefe, e.Jefe, e.Empresa)
	if err != nil {
		return nil, err
	}
	defer filas.Close()
	lista := []*fichaTecnico{}
	for filas.Next() {
		t := &fichaTecnico{Relaciones: []relacion{}}
		var idRel, idCol sql.NullInt64
		var nombreCol sql.NullString
		if err := filas.Scan(&t.ID, &t.Nombre, &t.Apellidos, &t.Telefono, &t.Activo, &t.Cobra, &t.Abiertos, &t.Instalar, &idRel, &idCol, &nombreCol, &t.Jefe.ID, &t.Jefe.Nombre); err != nil {
			return nil, err
		}
		if n := len(lista); n > 0 && lista[n-1].ID == t.ID {
			t = lista[n-1]
		} else {
			lista = append(lista, t)
		}
		if idRel.Valid {
			t.Relaciones = append(t.Relaciones, relacion{idRel.Int64, colonia{idCol.Int64, nombreCol.String}})
		}
	}
	return lista, filas.Err()
}

type datosTecnico struct {
	Nombre, Apellidos, Telefono, Contrasena string
	Activo, Cobra                           *bool
	IdAdministrador                         int64 // Solo lo usa el dueño: a quién le toca este técnico.
}

func (d *datosTecnico) validar(exigirClave bool) error {
	d.Nombre, d.Apellidos = strings.TrimSpace(d.Nombre), strings.TrimSpace(d.Apellidos)
	d.Telefono = normalizarTelefono(d.Telefono)
	switch {
	case utf8.RuneCountInString(d.Nombre) < 3 || utf8.RuneCountInString(d.Nombre) > 100:
		return fallo(http.StatusBadRequest, "El nombre debe tener entre 3 y 100 letras.")
	case d.Apellidos == "" || utf8.RuneCountInString(d.Apellidos) > 150:
		return fallo(http.StatusBadRequest, "Escribe los apellidos.")
	case d.Telefono == "":
		return fallo(http.StatusBadRequest, "El teléfono debe tener 10 dígitos.")
	case exigirClave && d.Activo == nil: // Al editar, sin estado se conserva el actual.
		return fallo(http.StatusBadRequest, "Elige el estado del técnico.")
	case (exigirClave || d.Contrasena != "") && (utf8.RuneCountInString(d.Contrasena) < 6 || len(d.Contrasena) > 200):
		return fallo(http.StatusBadRequest, "La contraseña debe tener al menos 6 caracteres.")
	}
	return nil
}

var errTelefono = fallo(http.StatusConflict, "Ya existe un técnico registrado con ese teléfono.")

func (s *servidor) crearTecnico(w http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	var d datosTecnico
	if err := leer(w, r, &d); err != nil {
		return nil, err
	}
	if err := d.validar(true); err != nil {
		return nil, err
	}
	jefe, err := s.jefeDe(r.Context(), e, d.IdAdministrador)
	if err != nil {
		return nil, err
	}
	if jefe == 0 {
		return nil, fallo(http.StatusBadRequest, "Elige a qué administrador pertenece.")
	}
	hash, err := cifrarContrasena(d.Contrasena)
	if err != nil {
		return nil, err
	}
	res, err := s.db.ExecContext(r.Context(), `INSERT INTO tecnico
			(nombre, apellidos, telefono, contrasena, activo, puestofk, administrador_fk, fk_idempresa, fecha_creacion)
		SELECT ?, ?, ?, ?, ?, p.id, ?, ?, ? FROM puesto p WHERE p.descripcion = 'Tecnico' ORDER BY p.id LIMIT 1`,
		d.Nombre, d.Apellidos, d.Telefono, hash, *d.Activo, jefe, e.Empresa, s.ahora())
	if duplicado(err) {
		return nil, errTelefono
	}
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, errors.New("falta el puesto 'Tecnico': ejecuta sql/001_soporte_tecnico.sql")
	}
	id, err := res.LastInsertId()
	return map[string]int64{"id": id}, err
}

// jefeDe: el administrador siempre se queda con sus técnicos; el dueño elige a uno activo de su empresa (0 = no eligió).
func (s *servidor) jefeDe(ctx context.Context, e empleado, elegido int64) (int64, error) {
	if e.Puesto != puestoDueno {
		return e.ID, nil
	}
	if elegido == 0 {
		return 0, nil
	}
	var ok bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM cliente WHERE id = ? AND puestofk = 1 AND fk_idempresa = ? AND COALESCE(activo, 0) <> 1)`, elegido, e.Empresa).Scan(&ok)
	if err == nil && !ok {
		err = fallo(http.StatusBadRequest, "Ese administrador no está activo en tu empresa.")
	}
	return elegido, err
}

func (s *servidor) editarTecnico(w http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	id, err := idRuta(r)
	if err != nil {
		return nil, err
	}
	var d datosTecnico
	if err := leer(w, r, &d); err != nil {
		return nil, err
	}
	if err := d.validar(false); err != nil {
		return nil, err
	}
	jefe, err := s.jefeDe(r.Context(), e, d.IdAdministrador)
	if err != nil {
		return nil, err
	}
	hash := ""
	if d.Contrasena != "" {
		if hash, err = cifrarContrasena(d.Contrasena); err != nil {
			return nil, err
		}
	}
	res, err := s.db.ExecContext(r.Context(), `UPDATE tecnico SET nombre = ?, apellidos = ?, telefono = ?, activo = COALESCE(?, activo), cobra = COALESCE(?, cobra),
			contrasena = IF(? = '', contrasena, ?), administrador_fk = COALESCE(NULLIF(?, 0), administrador_fk)
		WHERE id_tecnico = ? AND `+tecnicoPropio,
		d.Nombre, d.Apellidos, d.Telefono, d.Activo, d.Cobra, hash, hash, jefe, id, e.Jefe, e.Jefe, e.Empresa)
	if duplicado(err) {
		return nil, errTelefono
	}
	return confirmar(res, err, "No encontramos ese técnico.")
}

func confirmar(res sql.Result, err error, noExiste string) (any, error) {
	if err != nil {
		return nil, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return nil, errors.Join(err, fallo(http.StatusNotFound, noExiste))
	}
	return map[string]bool{"ok": true}, nil
}

// coloniasAdministrador: las suyas. El dueño consulta las de un administrador con ?administrador=.
func (s *servidor) coloniasAdministrador(_ http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	quien := e.ID
	if e.Puesto == puestoDueno {
		quien, _ = strconv.ParseInt(r.URL.Query().Get("administrador"), 10, 64)
	}
	filas, err := s.db.QueryContext(r.Context(), `SELECT DISTINCT c.id, c.comentario
		FROM administrador_colonia ac JOIN colonia c ON c.id = ac.coloniafk
		WHERE ac.clientefk = ? AND c.fk_idempresa = ? ORDER BY c.comentario`, quien, e.Empresa)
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

// crearRelacion solo inserta si el técnico y la colonia pertenecen a este administrador.
func (s *servidor) crearRelacion(w http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	var d struct{ IdTecnico, IdColonia int64 }
	if err := leer(w, r, &d); err != nil {
		return nil, err
	}
	res, err := s.db.ExecContext(r.Context(), `INSERT INTO tecnico_colonia (tecnicofk, coloniafk, fecha_asignacion)
		SELECT t.id_tecnico, c.id, ? FROM tecnico t JOIN colonia c ON c.fk_idempresa = t.fk_idempresa
		WHERE t.id_tecnico = ? AND (t.administrador_fk = ? OR ? = -1) AND t.fk_idempresa = ? AND c.id = ?
		  AND EXISTS (SELECT 1 FROM administrador_colonia ac WHERE ac.clientefk = t.administrador_fk AND ac.coloniafk = c.id)`,
		s.ahora(), d.IdTecnico, e.Jefe, e.Jefe, e.Empresa, d.IdColonia)
	if duplicado(err) {
		return nil, fallo(http.StatusConflict, "Ese técnico ya tiene asignada esa colonia.")
	}
	return confirmar(res, err, "Solo se le asignan colonias que tenga su administrador.")
}

func (s *servidor) eliminarRelacion(_ http.ResponseWriter, r *http.Request, e empleado) (any, error) {
	id, err := idRuta(r)
	if err != nil {
		return nil, err
	}
	res, err := s.db.ExecContext(r.Context(), `DELETE tc FROM tecnico_colonia tc JOIN tecnico t ON t.id_tecnico = tc.tecnicofk
		WHERE tc.id = ? AND (t.administrador_fk = ? OR ? = -1) AND t.fk_idempresa = ?`, id, e.Jefe, e.Jefe, e.Empresa)
	return confirmar(res, err, "Esa relación ya no existe.")
}
