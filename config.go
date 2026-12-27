package main

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"
)

type config struct {
	puerto, dsnUsuario, dsnClave, dbHost, dbPuerto, dbNombre string
	tokenKey, sesionSecreto                                  []byte
	origenes                                                 map[string]bool
	empresaPublica                                           int64 // 0 = se deduce de la base
}

// cargarEnv lee un archivo .env local. Las variables ya definidas (Railway) tienen prioridad.
func cargarEnv(ruta string) {
	f, err := os.Open(ruta)
	if err != nil {
		return
	}
	defer f.Close()
	for s := bufio.NewScanner(f); s.Scan(); {
		linea := strings.TrimSpace(s.Text())
		clave, valor, ok := strings.Cut(linea, "=")
		if !ok || strings.HasPrefix(linea, "#") {
			continue
		}
		clave = strings.TrimSpace(clave)
		if _, existe := os.LookupEnv(clave); !existe {
			os.Setenv(clave, strings.Trim(strings.TrimSpace(valor), `"`))
		}
	}
}

func env(clave, porDefecto string) string {
	if v := os.Getenv(clave); v != "" {
		return v
	}
	return porDefecto
}

func cargarConfig() (config, error) {
	cargarEnv(".env")
	c := config{
		puerto:        env("PORT", "8081"),
		dsnUsuario:    env("DB_USER", "root"),
		dsnClave:      os.Getenv("DB_PASSWORD"),
		dbHost:        env("DB_HOST", "127.0.0.1"),
		dbPuerto:      env("DB_PORT", "3306"),
		dbNombre:      os.Getenv("DB_NAME"),
		tokenKey:      []byte(os.Getenv("TOKEN_KEY")),
		sesionSecreto: []byte(os.Getenv("SESION_SECRETO")),
		origenes:      map[string]bool{},
	}
	for _, o := range strings.Split(env("CORS_ORIGENES", "http://localhost:4200"), ",") {
		c.origenes[strings.TrimRight(strings.TrimSpace(o), "/")] = true
	}
	if v := env("EMPRESA_PUBLICA", ""); v != "" {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil || id <= 0 {
			return c, fmt.Errorf("EMPRESA_PUBLICA debe ser el id_empresa dueño de la página web")
		}
		c.empresaPublica = id
	}
	if c.dbNombre == "" {
		return c, fmt.Errorf("falta la variable DB_NAME")
	}
	if n := len(c.tokenKey); n != 16 && n != 24 && n != 32 {
		return c, fmt.Errorf("TOKEN_KEY debe ser la misma clave de TokenEncryptionUtil.java (16 caracteres)")
	}
	if len(c.sesionSecreto) < 32 {
		return c, fmt.Errorf("SESION_SECRETO debe tener al menos 32 caracteres")
	}
	return c, nil
}
