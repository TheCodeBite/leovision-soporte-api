package main

import (
	"database/sql/driver"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// dinero guarda los importes en centavos enteros: así las sumas son exactas.
// En la base es DECIMAL(12,2) y en JSON, un número con dos decimales.
type dinero int64

const montoMaximo dinero = 1_000_000_00 // Un millón: por encima casi seguro es un error de captura.

func (d dinero) String() string {
	signo := ""
	if d < 0 {
		signo, d = "-", -d
	}
	return fmt.Sprintf("%s%d.%02d", signo, d/100, d%100)
}

// pesos lo escribe como se lee en pantalla: $1,250 o $1,250.50
func (d dinero) pesos() string {
	entero, centavos, _ := strings.Cut(d.String(), ".")
	signo := ""
	if strings.HasPrefix(entero, "-") {
		signo, entero = "-", entero[1:]
	}
	for i := len(entero) - 3; i > 0; i -= 3 {
		entero = entero[:i] + "," + entero[i:]
	}
	if centavos != "00" {
		entero += "." + centavos
	}
	return signo + "$" + entero
}

func leerDinero(t string) (dinero, error) {
	mal := fmt.Errorf("importe no válido: %q", t)
	limpio, negativo := strings.CutPrefix(strings.TrimSpace(t), "-")
	entero, decimales, _ := strings.Cut(limpio, ".")
	if d := strings.TrimRight(decimales, "0"); len(d) > 2 {
		return 0, mal // Más de dos decimales no es dinero.
	}
	n, err := strconv.ParseUint(entero, 10, 40)
	if err != nil {
		return 0, mal
	}
	c, err := strconv.ParseUint((decimales + "00")[:2], 10, 8)
	if err != nil {
		return 0, mal
	}
	d := dinero(n*100 + c)
	if negativo {
		d = -d
	}
	return d, nil
}

func (d *dinero) Scan(v any) (err error) {
	switch x := v.(type) {
	case []byte:
		*d, err = leerDinero(string(x))
	case string:
		*d, err = leerDinero(x)
	case int64:
		*d = dinero(x * 100)
	case float64: // Las tablas anteriores (pagos.monto, usuario.adeudo) usan DOUBLE.
		*d = dinero(math.Round(x * 100))
	default:
		err = fmt.Errorf("no se puede leer %T como importe", v)
	}
	return err
}

func (d dinero) Value() (driver.Value, error) { return d.String(), nil }
func (d dinero) MarshalJSON() ([]byte, error) { return []byte(d.String()), nil }
func (d *dinero) UnmarshalJSON(b []byte) (err error) {
	t := strings.Trim(string(b), `"`)
	if t == "null" || t == "" {
		return nil
	}
	*d, err = leerDinero(t)
	return err
}
