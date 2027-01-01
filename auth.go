package main

import (
	"crypto/aes"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	puestoAdministrador int64 = 1
	puestoCobrador      int64 = 2
	puestoDueno         int64 = 3

	duracionSesion = 24 * time.Hour

	todaLaEmpresa int64 = -1 // En lugar de un administrador: el dueño manda sobre todos.
	iteraciones         = 600_000
)

var (
	errSesion = fallo(http.StatusUnauthorized, "Tu sesión terminó. Inicia sesión de nuevo.")
	// 423 le avisa al panel que cierre la sesión del cobrador o administrador dado de baja.
	errBaja = fallo(http.StatusLocked, "Tu cuenta está dada de baja. Habla con tu administrador.")
)

type empleado struct {
	ID, Puesto, Empresa int64
	Nombre              string
	Asigna              bool  // Puede asignar técnicos: el administrador y el dueño siempre; el cobrador, con permiso.
	Jefe                int64 // Administrador de los técnicos que puede asignar. El dueño usa todaLaEmpresa.
	EditaCargos         bool  // Puede cambiar los cargos adicionales: el dueño siempre; el administrador, si el dueño no lo bloqueó.
}

type tecnico struct {
	ID, Empresa int64
	Nombre      string
	Cobra       bool // Puede recibir pagos en el domicilio.
}

// autenticarEmpleado abre el token que genera el backend Java (AES/ECB/PKCS5) y
// confirma en la base que el empleado, su puesto y su empresa siguen siendo válidos.
func (s *servidor) autenticarEmpleado(r *http.Request) (empleado, error) {
	var e empleado
	datos, err := base64.StdEncoding.DecodeString(r.Header.Get("data"))
	if err != nil || len(datos) == 0 || len(datos)%aes.BlockSize != 0 {
		return e, errSesion
	}
	bloque, err := aes.NewCipher(s.cfg.tokenKey)
	if err != nil {
		return e, err
	}
	for i := 0; i < len(datos); i += aes.BlockSize {
		bloque.Decrypt(datos[i:i+aes.BlockSize], datos[i:i+aes.BlockSize])
	}
	relleno := int(datos[len(datos)-1])
	if relleno == 0 || relleno > aes.BlockSize {
		return e, errSesion
	}
	var token struct {
		ID         int64  `json:"id"`
		Contrasena string `json:"contrasena"`
	}
	if json.Unmarshal(datos[:len(datos)-relleno], &token) != nil || token.ID == 0 {
		return e, errSesion
	}

	var clave string
	var baja bool
	err = s.db.QueryRowContext(r.Context(), `SELECT id, puestofk, fk_idempresa, CONCAT(nombre, ' ', apellidos), contrasena,
			puestofk IN (1, 2) AND COALESCE(activo, 0) = 1, puestofk IN (1, 3) OR (puestofk = 2 AND asigna_tecnico = 1),
			CASE puestofk WHEN 1 THEN id WHEN 3 THEN -1 ELSE COALESCE(administrador_fk, 0) END, puestofk = 3 OR (puestofk = 1 AND edita_cargos = 1)
		FROM cliente WHERE id = ? AND fk_idempresa IS NOT NULL`, token.ID).Scan(&e.ID, &e.Puesto, &e.Empresa, &e.Nombre, &clave, &baja, &e.Asigna, &e.Jefe, &e.EditaCargos)
	if errors.Is(err, sql.ErrNoRows) {
		return e, errSesion
	}
	if err != nil {
		return e, err
	}
	if subtle.ConstantTimeCompare([]byte(clave), []byte(token.Contrasena)) != 1 {
		return e, errSesion
	}
	if baja {
		return e, errBaja
	}
	return e, nil
}

func (s *servidor) firmar(texto string) string {
	h := hmac.New(sha256.New, s.cfg.sesionSecreto)
	h.Write([]byte(texto))
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil))
}

// El token del técnico es "id.vencimiento.firma": no se puede alterar ni alargar desde el navegador.
func (s *servidor) crearTokenTecnico(id int64, vence time.Time) string {
	texto := fmt.Sprintf("%d.%d", id, vence.Unix())
	return texto + "." + s.firmar(texto)
}

func (s *servidor) autenticarTecnico(r *http.Request) (tecnico, error) {
	var t tecnico
	partes := strings.Split(r.Header.Get("tecnico-token"), ".")
	if len(partes) != 3 || !hmac.Equal([]byte(partes[2]), []byte(s.firmar(partes[0]+"."+partes[1]))) {
		return t, errSesion
	}
	vence, err := strconv.ParseInt(partes[1], 10, 64)
	if err != nil || time.Now().Unix() >= vence {
		return t, errSesion
	}
	err = s.db.QueryRowContext(r.Context(), `SELECT id_tecnico, fk_idempresa, CONCAT(nombre, ' ', apellidos), cobra
		FROM tecnico WHERE id_tecnico = ? AND activo = 1`, partes[0]).Scan(&t.ID, &t.Empresa, &t.Nombre, &t.Cobra)
	if errors.Is(err, sql.ErrNoRows) {
		return t, errSesion
	}
	return t, err
}

func cifrarContrasena(clave string) (string, error) {
	sal := make([]byte, 16)
	if _, err := rand.Read(sal); err != nil {
		return "", err
	}
	h, err := pbkdf2.Key(sha256.New, clave, sal, iteraciones, 32)
	if err != nil {
		return "", err
	}
	b := base64.RawStdEncoding
	return fmt.Sprintf("pbkdf2$%d$%s$%s", iteraciones, b.EncodeToString(sal), b.EncodeToString(h)), nil
}

func contrasenaCorrecta(guardada, clave string) bool {
	p := strings.Split(guardada, "$")
	if len(p) != 4 {
		return false
	}
	n, err1 := strconv.Atoi(p[1])
	sal, err2 := base64.RawStdEncoding.DecodeString(p[2])
	esperado, err3 := base64.RawStdEncoding.DecodeString(p[3])
	if err1 != nil || err2 != nil || err3 != nil {
		return false
	}
	h, err := pbkdf2.Key(sha256.New, clave, sal, n, len(esperado))
	return err == nil && subtle.ConstantTimeCompare(h, esperado) == 1
}

// hashFalso iguala el tiempo de respuesta cuando el teléfono no existe.
var hashFalso = sync.OnceValue(func() string { h, _ := cifrarContrasena("sin-usuario"); return h })

func (s *servidor) iniciarSesionTecnico(w http.ResponseWriter, r *http.Request) (any, error) {
	var req struct{ Telefono, Contrasena string }
	if err := leer(w, r, &req); err != nil {
		return nil, err
	}
	telefono := normalizarTelefono(req.Telefono)
	if telefono == "" || req.Contrasena == "" {
		return nil, fallo(http.StatusBadRequest, "Escribe tu teléfono de 10 dígitos y tu contraseña.")
	}
	llave := telefono + "|" + ipCliente(r)
	if !s.intento.permitido(llave, 8) || !s.intento.permitido(telefono, 40) {
		return nil, fallo(http.StatusTooManyRequests, "Demasiados intentos. Espera 10 minutos y vuelve a intentar.")
	}

	var id int64
	var nombre, apellidos, clave, empresa string
	var logo sql.NullString
	var activo bool
	err := s.db.QueryRowContext(r.Context(), `SELECT t.id_tecnico, t.nombre, t.apellidos, t.contrasena, t.activo, e.nombre_empresa, e.url_logo
		FROM tecnico t JOIN empresa e ON e.id_empresa = t.fk_idempresa WHERE t.telefono = ?`, telefono).
		Scan(&id, &nombre, &apellidos, &clave, &activo, &empresa, &logo)
	if errors.Is(err, sql.ErrNoRows) {
		clave = hashFalso()
	} else if err != nil {
		return nil, err
	}
	if !contrasenaCorrecta(clave, req.Contrasena) || id == 0 {
		s.intento.registrarFallo(llave)
		s.intento.registrarFallo(telefono)
		return nil, fallo(http.StatusUnauthorized, "Teléfono o contraseña incorrectos.")
	}
	if !activo {
		return nil, fallo(http.StatusForbidden, "Tu cuenta está inactiva. Habla con tu administrador.")
	}
	s.intento.limpiar(llave)
	s.intento.limpiar(telefono)
	vence := s.ahora().Add(duracionSesion)
	return map[string]any{
		"token": s.crearTokenTecnico(id, vence), "vence": vence,
		"tecnico": map[string]any{"id": id, "nombre": nombre, "apellidos": apellidos, "telefono": telefono, "empresa": empresa, "logo": logo.String},
	}, nil
}

func ipCliente(r *http.Request) string {
	if ip := r.Header.Get("X-Real-IP"); ip != "" { // Railway envía aquí la IP real.
		return ip
	}
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	return ip
}

// limitador frena 10 minutos tras demasiadas contraseñas incorrectas (8 por conexión, 40 por teléfono).
type limitador struct {
	mu     sync.Mutex
	fallos map[string]registro
}

type registro struct {
	n     int
	hasta time.Time
}

func nuevoLimitador() *limitador { return &limitador{fallos: map[string]registro{}} }

func (l *limitador) permitido(k string, maximo int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	r, ok := l.fallos[k]
	return !ok || r.n < maximo || time.Now().After(r.hasta)
}

func (l *limitador) registrarFallo(k string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	ahora := time.Now()
	if len(l.fallos) > 5000 {
		for c, r := range l.fallos {
			if ahora.After(r.hasta) {
				delete(l.fallos, c)
			}
		}
	}
	r := l.fallos[k]
	if ahora.After(r.hasta) {
		r.n = 0
	}
	l.fallos[k] = registro{r.n + 1, ahora.Add(10 * time.Minute)}
}

func (l *limitador) limpiar(k string) { l.mu.Lock(); delete(l.fallos, k); l.mu.Unlock() }
