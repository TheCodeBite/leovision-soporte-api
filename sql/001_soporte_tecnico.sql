-- =====================================================================
-- LEOVISION · Módulo de soporte técnico (técnicos, reportes y tickets)
-- Ejecutar UNA vez en la base de datos ANTES de desplegar el microservicio.
-- No modifica ninguna tabla existente. Se puede volver a ejecutar sin duplicar.
-- =====================================================================

SET NAMES utf8mb4;

-- 0) VERIFICACIÓN: las cinco columnas deben decir "bigint".
--    Si alguna dice "int", cambia BIGINT por INT en la llave foránea correspondiente.
SELECT table_name, column_name, column_type
FROM information_schema.columns
WHERE table_schema = DATABASE()
  AND (table_name, column_name) IN
      (('empresa','id_empresa'), ('cliente','id'), ('colonia','id'), ('usuario','id_usuario'), ('puesto','id'));

-- 1) NUEVO PUESTO
INSERT INTO puesto (descripcion)
SELECT 'Tecnico' FROM DUAL
WHERE NOT EXISTS (SELECT 1 FROM puesto WHERE descripcion = 'Tecnico');

-- 2) TÉCNICOS (inician sesión con su teléfono, que es único)
CREATE TABLE IF NOT EXISTS tecnico (
  id_tecnico       BIGINT       NOT NULL AUTO_INCREMENT,
  nombre           VARCHAR(100) NOT NULL,
  apellidos        VARCHAR(150) NOT NULL,
  telefono         VARCHAR(10)  NOT NULL,
  contrasena       VARCHAR(255) NOT NULL COMMENT 'Hash PBKDF2, nunca texto plano',
  editor           INT          NULL DEFAULT NULL,
  activo           TINYINT(1)   NOT NULL DEFAULT 1 COMMENT '1 = activo, 0 = inactivo',
  puestofk         BIGINT       NOT NULL,
  administrador_fk BIGINT       NOT NULL COMMENT 'Administrador que lo dio de alta',
  fk_idempresa     BIGINT       NOT NULL,
  fecha_creacion   DATETIME     NOT NULL,
  PRIMARY KEY (id_tecnico),
  UNIQUE KEY uk_tecnico_telefono (telefono),
  KEY idx_tecnico_administrador (administrador_fk, activo),
  CONSTRAINT fk_tecnico_puesto        FOREIGN KEY (puestofk)         REFERENCES puesto (id),
  CONSTRAINT fk_tecnico_administrador FOREIGN KEY (administrador_fk) REFERENCES cliente (id),
  CONSTRAINT fk_tecnico_empresa       FOREIGN KEY (fk_idempresa)     REFERENCES empresa (id_empresa)
);

-- 3) COLONIAS DE CADA TÉCNICO
--    Un técnico puede tener varias colonias y una colonia varios técnicos,
--    pero la misma pareja técnico-colonia no se puede repetir.
CREATE TABLE IF NOT EXISTS tecnico_colonia (
  id               BIGINT   NOT NULL AUTO_INCREMENT,
  tecnicofk        BIGINT   NOT NULL,
  coloniafk        BIGINT   NOT NULL,
  fecha_asignacion DATETIME NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_tecnico_colonia (tecnicofk, coloniafk),
  KEY idx_tecnico_colonia_colonia (coloniafk),
  CONSTRAINT fk_tecnico_colonia_tecnico FOREIGN KEY (tecnicofk) REFERENCES tecnico (id_tecnico),
  CONSTRAINT fk_tecnico_colonia_colonia FOREIGN KEY (coloniafk) REFERENCES colonia (id)
);

-- 4) CATÁLOGO DE FALLOS
CREATE TABLE IF NOT EXISTS tipo_fallo (
  id_tipo_fallo BIGINT       NOT NULL AUTO_INCREMENT,
  descripcion   VARCHAR(120) NOT NULL,
  activo        TINYINT(1)   NOT NULL DEFAULT 1 COMMENT '0 lo oculta del formulario sin borrar el historial',
  PRIMARY KEY (id_tipo_fallo),
  UNIQUE KEY uk_tipo_fallo_descripcion (descripcion)
);

INSERT INTO tipo_fallo (descripcion)
SELECT nuevo.descripcion
FROM (SELECT 'Sin conexión a internet' AS descripcion
      UNION ALL SELECT 'Cambio de domicilio'
      UNION ALL SELECT 'Fibra dañada o rota') AS nuevo
WHERE NOT EXISTS (SELECT 1 FROM tipo_fallo t WHERE t.descripcion = nuevo.descripcion);

-- Para agregar más fallos:
-- INSERT INTO tipo_fallo (descripcion) VALUES ('Señal intermitente');

-- 5) TICKETS (id_ticket es el número que se le da al cliente)
--    estado: PENDIENTE -> ASIGNADO -> TOMADO -> ATENDIENDO -> CERRADO
CREATE TABLE IF NOT EXISTS ticket (
  id_ticket         BIGINT      NOT NULL AUTO_INCREMENT,
  usuariofk         BIGINT      NOT NULL COMMENT 'Cliente que presenta el fallo',
  coloniafk         BIGINT      NOT NULL,
  fk_idempresa      BIGINT      NOT NULL,
  tipo_fallofk      BIGINT      NOT NULL,
  telefono_contacto VARCHAR(10) NOT NULL,
  descripcion       TEXT        NULL,
  estado            VARCHAR(12) NOT NULL DEFAULT 'PENDIENTE',
  creado_por        BIGINT      NOT NULL COMMENT 'Cobrador o administrador que lo levantó',
  asignado_por      BIGINT      NULL,
  tecnicofk         BIGINT      NULL,
  solucion          TEXT        NULL,
  fecha_creacion    DATETIME    NOT NULL,
  fecha_asignacion  DATETIME    NULL,
  fecha_tomado      DATETIME    NULL,
  fecha_atendiendo  DATETIME    NULL,
  fecha_cierre      DATETIME    NULL,
  PRIMARY KEY (id_ticket),
  KEY idx_ticket_colonia_estado (coloniafk, estado, fecha_creacion),
  KEY idx_ticket_tecnico_estado (tecnicofk, estado),
  KEY idx_ticket_usuario (usuariofk, estado),
  CONSTRAINT chk_ticket_estado CHECK (estado IN ('PENDIENTE','ASIGNADO','TOMADO','ATENDIENDO','CERRADO')),
  CONSTRAINT fk_ticket_usuario      FOREIGN KEY (usuariofk)    REFERENCES usuario (id_usuario),
  CONSTRAINT fk_ticket_colonia      FOREIGN KEY (coloniafk)    REFERENCES colonia (id),
  CONSTRAINT fk_ticket_empresa      FOREIGN KEY (fk_idempresa) REFERENCES empresa (id_empresa),
  CONSTRAINT fk_ticket_tipo_fallo   FOREIGN KEY (tipo_fallofk) REFERENCES tipo_fallo (id_tipo_fallo),
  CONSTRAINT fk_ticket_creado_por   FOREIGN KEY (creado_por)   REFERENCES cliente (id),
  CONSTRAINT fk_ticket_asignado_por FOREIGN KEY (asignado_por) REFERENCES cliente (id),
  CONSTRAINT fk_ticket_tecnico      FOREIGN KEY (tecnicofk)    REFERENCES tecnico (id_tecnico)
);

-- 6) HISTORIAL: una fila por cada cambio, incluidas las reasignaciones
CREATE TABLE IF NOT EXISTS ticket_historial (
  id        BIGINT      NOT NULL AUTO_INCREMENT,
  ticketfk  BIGINT      NOT NULL,
  estado    VARCHAR(12) NOT NULL,
  actor     VARCHAR(255) NOT NULL COMMENT 'Nombre de quien hizo el cambio',
  tecnicofk BIGINT      NULL,
  fecha     DATETIME    NOT NULL,
  PRIMARY KEY (id),
  KEY idx_ticket_historial_ticket (ticketfk, id),
  CONSTRAINT fk_ticket_historial_ticket  FOREIGN KEY (ticketfk)  REFERENCES ticket (id_ticket),
  CONSTRAINT fk_ticket_historial_tecnico FOREIGN KEY (tecnicofk) REFERENCES tecnico (id_tecnico)
);

-- =====================================================================
-- PARA DESHACER TODO (borra técnicos y tickets; no toca tus tablas actuales):
-- DROP TABLE ticket_historial, ticket, tecnico_colonia, tecnico, tipo_fallo;
-- DELETE FROM puesto WHERE descripcion = 'Tecnico';
-- =====================================================================
