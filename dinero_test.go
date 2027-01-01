package main

import (
	"encoding/json"
	"testing"
)

func TestDinero(t *testing.T) {
	for texto, quiero := range map[string]dinero{"0": 0, "150": 15000, "150.5": 15050, "0.01": 1, "-20.10": -2010, "99.990": 9999, "1000000": 100000000} {
		if d, err := leerDinero(texto); err != nil || d != quiero {
			t.Errorf("leerDinero(%q) = %d, %v", texto, d, err)
		}
	}
	for _, texto := range []string{"", "abc", "1.234", "1e3", "NaN", "1,000", "--5", "5.-1", "999999999999999"} {
		if d, err := leerDinero(texto); err == nil {
			t.Errorf("leerDinero(%q) debió fallar y dio %d", texto, d)
		}
	}
	// 0.1 + 0.2 con decimales flotantes no da 0.3; en centavos sí.
	a, _ := leerDinero("0.1")
	b, _ := leerDinero("0.2")
	if a+b != 30 {
		t.Error("la suma no es exacta")
	}
	if s := dinero(123456789).pesos(); s != "$1,234,567.89" {
		t.Error(s)
	}
	if s := dinero(85000).pesos(); s != "$850" {
		t.Error(s)
	}
	j, _ := json.Marshal(map[string]dinero{"x": 30050})
	if string(j) != `{"x":300.50}` {
		t.Error(string(j))
	}
	var f dinero
	if f.Scan(299.99999999999994) != nil || f != 30000 {
		t.Error("DOUBLE mal redondeado", f)
	}
}

func TestEnlistar(t *testing.T) {
	if s := conceptoPago("TECNICO", []string{"Reparación de fibra óptica", "Cambio de conector", "Cambio de contraseña"}); s != "Costo de reparación: reparación de fibra óptica, cambio de conector y cambio de contraseña." {
		t.Error(s)
	}
	if s := conceptoPago("INSTALACION", []string{"Instalación de Internet"}); s != "Costo de instalación: instalación de Internet." {
		t.Error(s)
	}
}
