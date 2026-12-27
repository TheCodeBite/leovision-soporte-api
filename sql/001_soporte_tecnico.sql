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
-- =====================================================================
-- LEOVISION · Contratos (solicitudes de instalación) y planes públicos
-- Ejecutar DESPUÉS de 001_soporte_tecnico.sql.
-- No modifica ninguna tabla existente. Se puede volver a ejecutar sin duplicar.
-- =====================================================================

SET NAMES utf8mb4;

-- 1) PLANES QUE SE MUESTRAN EN LA PÁGINA PÚBLICA
--    La página los lee de aquí: para cambiar un precio basta un UPDATE, sin volver a publicar.
CREATE TABLE IF NOT EXISTS plan_publico (
  id_plan            BIGINT      NOT NULL AUTO_INCREMENT,
  nombre             VARCHAR(80) NOT NULL,
  velocidad_bajada   INT         NOT NULL DEFAULT 0 COMMENT 'Megas; 0 = sin internet',
  velocidad_subida   INT         NOT NULL DEFAULT 0,
  precio             INT         NOT NULL,
  precio_promocional INT         NULL,
  instalacion        INT         NOT NULL,
  tv                 TINYINT(1)  NOT NULL DEFAULT 0 COMMENT '1 = aparece en Internet + TV',
  orden              INT         NOT NULL DEFAULT 0,
  activo             TINYINT(1)  NOT NULL DEFAULT 1 COMMENT '0 lo oculta de la página sin borrar el historial',
  PRIMARY KEY (id_plan),
  UNIQUE KEY uk_plan_publico_nombre (nombre)
);

INSERT INTO plan_publico (nombre, velocidad_bajada, velocidad_subida, precio, precio_promocional, instalacion, tv, orden)
SELECT n.* FROM (
  SELECT 'Solo Tv' AS nombre, 0 AS bajada, 0 AS subida, 100 AS precio, NULL AS promo, 200 AS instalacion, 0 AS tv, 1 AS orden
  UNION ALL SELECT 'Básico',            15,  15, 250, NULL, 550, 0, 2
  UNION ALL SELECT 'Intermedio',        30,  30, 300, NULL, 550, 0, 3
  UNION ALL SELECT 'Alto',              80,  85, 600, NULL, 550, 0, 4
  UNION ALL SELECT 'Básico + TV',       20,  20, 350,  300, 650, 1, 5
  UNION ALL SELECT 'Intermedio + TV',   40,  40, 400, NULL, 650, 1, 6
  UNION ALL SELECT 'Alto + TV',        120, 120, 700, NULL, 650, 1, 7
) AS n
WHERE NOT EXISTS (SELECT 1 FROM plan_publico p WHERE p.nombre = n.nombre);

-- 2) CONTRATOS POR INSTALAR
--    Viven aparte de los clientes. Al completar la instalación se crea el registro en "usuario"
--    y aquí queda guardado cuál fue (usuariofk), para medir quién levanta más y en qué colonia.
--    estado: PENDIENTE -> COMPLETADO | CANCELADO
CREATE TABLE IF NOT EXISTS solicitud_contrato (
  id_solicitud       BIGINT       NOT NULL AUTO_INCREMENT,
  nombre             VARCHAR(100) NOT NULL,
  apellidos          VARCHAR(150) NOT NULL,
  telefono           VARCHAR(10)  NOT NULL,
  coloniafk          BIGINT       NOT NULL,
  direccion          VARCHAR(255) NULL,
  referencia         VARCHAR(255) NOT NULL,
  comentarios        VARCHAR(500) NULL,
  plan_publicofk     BIGINT       NULL COMMENT 'Plan que el cliente eligió en la página',
  paquete_internetfk BIGINT       NULL COMMENT 'Plan que indicó el empleado; opcional',
  plan_nombre        VARCHAR(255) NULL COMMENT 'Copia del plan al momento de pedirlo',
  plan_precio        INT          NULL,
  estado             VARCHAR(12)  NOT NULL DEFAULT 'PENDIENTE',
  levantado_por      BIGINT       NULL COMMENT 'Empleado que lo levantó. NULL = lo pidió el propio cliente en la página',
  fk_idempresa       BIGINT       NOT NULL,
  usuariofk          BIGINT       NULL COMMENT 'Cliente creado al completar la instalación',
  atendido_por       BIGINT       NULL COMMENT 'Quien lo completó o canceló',
  motivo_cancelacion VARCHAR(255) NULL,
  fecha_creacion     DATETIME     NOT NULL,
  fecha_cierre       DATETIME     NULL COMMENT 'Cuándo se completó o canceló',
  PRIMARY KEY (id_solicitud),
  KEY idx_solicitud_empresa (fk_idempresa, estado, fecha_creacion),
  KEY idx_solicitud_fecha (fk_idempresa, fecha_creacion),
  KEY idx_solicitud_telefono (telefono, estado),
  CONSTRAINT chk_solicitud_estado CHECK (estado IN ('PENDIENTE','COMPLETADO','CANCELADO')),
  CONSTRAINT fk_solicitud_colonia   FOREIGN KEY (coloniafk)          REFERENCES colonia (id),
  CONSTRAINT fk_solicitud_plan      FOREIGN KEY (plan_publicofk)     REFERENCES plan_publico (id_plan),
  CONSTRAINT fk_solicitud_paquete   FOREIGN KEY (paquete_internetfk) REFERENCES paquete_internet (id),
  CONSTRAINT fk_solicitud_empleado  FOREIGN KEY (levantado_por)      REFERENCES cliente (id),
  CONSTRAINT fk_solicitud_empresa   FOREIGN KEY (fk_idempresa)       REFERENCES empresa (id_empresa),
  CONSTRAINT fk_solicitud_usuario   FOREIGN KEY (usuariofk)          REFERENCES usuario (id_usuario) ON DELETE SET NULL,
  CONSTRAINT fk_solicitud_atendio   FOREIGN KEY (atendido_por)       REFERENCES cliente (id)
);

-- Cambiar el precio de un plan de la página:
-- UPDATE plan_publico SET precio = 320 WHERE nombre = 'Intermedio';

-- =====================================================================
-- PARA DESHACER (borra los contratos; no toca clientes ni tickets):
-- DROP TABLE solicitud_contrato, plan_publico;
-- =====================================================================
-- =====================================================================
-- LEOVISION · Asignar las instalaciones (contratos) a los técnicos
-- Ejecutar DESPUÉS de 002_contratos.sql.
-- Solo cambia la tabla solicitud_contrato. Se puede volver a ejecutar sin duplicar.
-- =====================================================================

SET NAMES utf8mb4;

-- 1) TÉCNICO ASIGNADO Y HORA DE CADA PASO
--    estado: PENDIENTE -> ASIGNADO -> TOMADO -> ATENDIENDO -> COMPLETADO (o CANCELADO)
SET @falta = (SELECT COUNT(*) = 0 FROM information_schema.columns
              WHERE table_schema = DATABASE() AND table_name = 'solicitud_contrato' AND column_name = 'tecnicofk');
SET @cambio = IF(@falta, 'ALTER TABLE solicitud_contrato
  ADD COLUMN tecnicofk BIGINT NULL COMMENT ''Técnico que hará la instalación'' AFTER usuariofk,
  ADD COLUMN asignado_por BIGINT NULL AFTER tecnicofk,
  ADD COLUMN alta_tecnicofk BIGINT NULL COMMENT ''Técnico que dio el alta. NULL si la dio un administrador (atendido_por)'' AFTER atendido_por,
  ADD COLUMN fecha_asignacion DATETIME NULL AFTER fecha_creacion,
  ADD COLUMN fecha_tomado DATETIME NULL AFTER fecha_asignacion,
  ADD COLUMN fecha_atendiendo DATETIME NULL AFTER fecha_tomado,
  ADD KEY idx_solicitud_tecnico (tecnicofk, estado),
  DROP CHECK chk_solicitud_estado,
  ADD CONSTRAINT chk_solicitud_estado CHECK (estado IN (''PENDIENTE'',''ASIGNADO'',''TOMADO'',''ATENDIENDO'',''COMPLETADO'',''CANCELADO'')),
  ADD CONSTRAINT fk_solicitud_tecnico FOREIGN KEY (tecnicofk) REFERENCES tecnico (id_tecnico),
  ADD CONSTRAINT fk_solicitud_asigno FOREIGN KEY (asignado_por) REFERENCES cliente (id),
  ADD CONSTRAINT fk_solicitud_alta_tecnico FOREIGN KEY (alta_tecnicofk) REFERENCES tecnico (id_tecnico)', 'DO 0');
PREPARE cambio FROM @cambio;
EXECUTE cambio;
DEALLOCATE PREPARE cambio;

-- 2) HISTORIAL: una fila por cada paso, incluidos los cambios de técnico
CREATE TABLE IF NOT EXISTS solicitud_historial (
  id          BIGINT       NOT NULL AUTO_INCREMENT,
  solicitudfk BIGINT       NOT NULL,
  estado      VARCHAR(12)  NOT NULL,
  actor       VARCHAR(255) NOT NULL COMMENT 'Nombre de quien hizo el cambio',
  tecnicofk   BIGINT       NULL,
  fecha       DATETIME     NOT NULL,
  PRIMARY KEY (id),
  KEY idx_solicitud_historial (solicitudfk, id),
  CONSTRAINT fk_solicitud_historial_solicitud FOREIGN KEY (solicitudfk) REFERENCES solicitud_contrato (id_solicitud),
  CONSTRAINT fk_solicitud_historial_tecnico   FOREIGN KEY (tecnicofk)   REFERENCES tecnico (id_tecnico)
);

-- 3) Los contratos que ya existían entran al historial con lo que se sabe de ellos.
INSERT INTO solicitud_historial (solicitudfk, estado, actor, fecha)
SELECT x.id_solicitud, x.estado, x.actor, x.fecha FROM (
  SELECT k.id_solicitud, 'PENDIENTE' AS estado, COALESCE(CONCAT(p.nombre, ' ', p.apellidos), 'El cliente, desde la página') AS actor, k.fecha_creacion AS fecha
  FROM solicitud_contrato k LEFT JOIN cliente p ON p.id = k.levantado_por
  UNION ALL
  SELECT k.id_solicitud, k.estado, COALESCE(CONCAT(a.nombre, ' ', a.apellidos), '—'), k.fecha_cierre
  FROM solicitud_contrato k LEFT JOIN cliente a ON a.id = k.atendido_por WHERE k.fecha_cierre IS NOT NULL
) AS x
WHERE NOT EXISTS (SELECT 1 FROM solicitud_historial h WHERE h.solicitudfk = x.id_solicitud)
ORDER BY x.id_solicitud, x.fecha;
