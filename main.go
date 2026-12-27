// Microservicio de soporte técnico de Leovision: técnicos, reportes y tickets.
package main

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/go-sql-driver/mysql"
)

type servidor struct {
	cfg     config
	db      *sql.DB
	zona    *time.Location
	intento *limitador
}

func main() {
	log.SetFlags(log.LstdFlags | log.LUTC)
	cfg, err := cargarConfig()
	if err != nil {
		log.Fatal("Configuración: ", err)
	}
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(48 << 20) // Pide al recolector mantener el proceso por debajo de ~48 MB.
	}
	zona, err := time.LoadLocation("America/Mexico_City")
	if err != nil {
		log.Fatal(err)
	}

	dsn := mysql.NewConfig()
	dsn.User, dsn.Passwd, dsn.Net = cfg.dsnUsuario, cfg.dsnClave, "tcp"
	dsn.Addr, dsn.DBName = cfg.dbHost+":"+cfg.dbPuerto, cfg.dbNombre
	dsn.ParseTime, dsn.Loc = true, zona
	dsn.Timeout, dsn.ReadTimeout, dsn.WriteTimeout = 10*time.Second, 20*time.Second, 20*time.Second
	dsn.ClientFoundRows = true
	db, err := sql.Open("mysql", dsn.FormatDSN())
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(5)
	db.SetMaxIdleConns(1)
	db.SetConnMaxIdleTime(2 * time.Minute)
	db.SetConnMaxLifetime(20 * time.Minute)
	ctx, cancelar := context.WithTimeout(context.Background(), 15*time.Second)
	if err := db.PingContext(ctx); err != nil {
		log.Fatal("No se pudo conectar a MySQL: ", err)
	}
	cancelar()

	s := &servidor{cfg: cfg, db: db, zona: zona, intento: nuevoLimitador()}
	s.ubicarEmpresaPublica()
	web := &http.Server{
		Addr: ":" + cfg.puerto, Handler: s.rutas(),
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 20 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second,
	}
	go func() {
		log.Printf("Soporte escuchando en el puerto %s (base %s en %s)", cfg.puerto, cfg.dbNombre, cfg.dbHost)
		if err := web.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()

	fin := make(chan os.Signal, 1)
	signal.Notify(fin, os.Interrupt, syscall.SIGTERM)
	<-fin
	ctx, cancelar = context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelar()
	_ = web.Shutdown(ctx)
}

func (s *servidor) ahora() time.Time { return time.Now().In(s.zona).Truncate(time.Second) }
