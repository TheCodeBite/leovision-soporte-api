-- =====================================================================
-- LEOVISION · Cargos adicionales: instalaciones y servicios técnicos
-- Ejecutar DESPUÉS de 004 y ANTES de publicar la nueva versión del servicio.
-- No toca "pagos" ni "historial": las mensualidades siguen exactamente igual.
-- No borra nada. Se puede volver a ejecutar sin duplicar.
-- =====================================================================

SET NAMES utf8mb4;

-- 1) CATÁLOGO DE INSTALACIONES (cada empresa tiene el suyo)
CREATE TABLE IF NOT EXISTS cargo_instalacion (
  id_cargo_instalacion BIGINT        NOT NULL AUTO_INCREMENT,
  fk_idempresa         BIGINT        NOT NULL,
  nombre               VARCHAR(120)  NOT NULL,
  descripcion          VARCHAR(255)  NULL,
  precio               DECIMAL(12,2) NOT NULL COMMENT '0 = instalación gratuita',
  activo               TINYINT(1)    NOT NULL DEFAULT 1 COMMENT '0 lo quita de contratos nuevos sin borrar el historial',
  creado_por           BIGINT        NOT NULL,
  actualizado_por      BIGINT        NOT NULL,
  fecha_creacion       DATETIME      NOT NULL,
  fecha_actualizacion  DATETIME      NOT NULL,
  PRIMARY KEY (id_cargo_instalacion),
  UNIQUE KEY uk_cargo_instalacion_nombre (fk_idempresa, nombre),
  CONSTRAINT chk_cargo_instalacion_precio CHECK (precio >= 0),
  CONSTRAINT fk_cargo_instalacion_empresa FOREIGN KEY (fk_idempresa)    REFERENCES empresa (id_empresa),
  CONSTRAINT fk_cargo_instalacion_creo    FOREIGN KEY (creado_por)      REFERENCES cliente (id),
  CONSTRAINT fk_cargo_instalacion_cambio  FOREIGN KEY (actualizado_por) REFERENCES cliente (id)
);

-- 2) PRECIO DE CADA EMPRESA PARA EL CATÁLOGO GLOBAL (tipo_fallo no se modifica)
--    Sin fila o con precio NULL = sin configurar. Con precio 0 = gratuito.
CREATE TABLE IF NOT EXISTS precio_servicio (
  fk_idempresa        BIGINT        NOT NULL,
  tipo_fallofk        BIGINT        NOT NULL,
  precio              DECIMAL(12,2) NULL COMMENT 'NULL = sin configurar, 0 = gratuito',
  actualizado_por     BIGINT        NOT NULL,
  fecha_creacion      DATETIME      NOT NULL,
  fecha_actualizacion DATETIME      NOT NULL,
  PRIMARY KEY (fk_idempresa, tipo_fallofk),
  CONSTRAINT chk_precio_servicio CHECK (precio IS NULL OR precio >= 0),
  CONSTRAINT fk_precio_servicio_empresa FOREIGN KEY (fk_idempresa)    REFERENCES empresa (id_empresa),
  CONSTRAINT fk_precio_servicio_fallo   FOREIGN KEY (tipo_fallofk)    REFERENCES tipo_fallo (id_tipo_fallo),
  CONSTRAINT fk_precio_servicio_cambio  FOREIGN KEY (actualizado_por) REFERENCES cliente (id)
);

-- 3) VARIAS INCIDENCIAS POR REPORTE
--    REPORTADA = lo que dijo el cliente. DIAGNOSTICO = lo que encontró el técnico.
--    Lo que se reparó y se cobra vive en cargo_detalle.
CREATE TABLE IF NOT EXISTS ticket_incidencia (
  id           BIGINT      NOT NULL AUTO_INCREMENT,
  ticketfk     BIGINT      NOT NULL,
  tipo_fallofk BIGINT      NOT NULL,
  etapa        VARCHAR(12) NOT NULL DEFAULT 'REPORTADA',
  PRIMARY KEY (id),
  UNIQUE KEY uk_ticket_incidencia (ticketfk, etapa, tipo_fallofk),
  CONSTRAINT chk_ticket_incidencia_etapa CHECK (etapa IN ('REPORTADA','DIAGNOSTICO')),
  CONSTRAINT fk_ticket_incidencia_ticket FOREIGN KEY (ticketfk)     REFERENCES ticket (id_ticket),
  CONSTRAINT fk_ticket_incidencia_fallo  FOREIGN KEY (tipo_fallofk) REFERENCES tipo_fallo (id_tipo_fallo)
);

-- Los reportes que ya existen pasan con el fallo que tenían.
INSERT INTO ticket_incidencia (ticketfk, tipo_fallofk, etapa)
SELECT k.id_ticket, k.tipo_fallofk, 'REPORTADA' FROM ticket k
WHERE k.tipo_fallofk IS NOT NULL AND NOT EXISTS (SELECT 1 FROM ticket_incidencia i WHERE i.ticketfk = k.id_ticket AND i.etapa = 'REPORTADA');

-- tipo_fallofk puede quedar vacío: "El cliente desconoce el motivo del fallo".
SET @falta = (SELECT COUNT(*) = 0 FROM information_schema.columns
              WHERE table_schema = DATABASE() AND table_name = 'ticket' AND column_name = 'diagnostico');
SET @cambio = IF(@falta, 'ALTER TABLE ticket
  MODIFY COLUMN tipo_fallofk BIGINT NULL COMMENT ''Primera incidencia. NULL = el cliente desconoce la causa'',
  ADD COLUMN diagnostico TEXT NULL COMMENT ''Lo que encontró el técnico'' AFTER descripcion', 'DO 0');
PREPARE cambio FROM @cambio; EXECUTE cambio; DEALLOCATE PREPARE cambio;

-- 4) TÉCNICOS: si pueden recibir dinero en el domicilio. El administrador lo cambia desde Técnicos.
SET @falta = (SELECT COUNT(*) = 0 FROM information_schema.columns
              WHERE table_schema = DATABASE() AND table_name = 'tecnico' AND column_name = 'cobra');
SET @cambio = IF(@falta, 'ALTER TABLE tecnico
  ADD COLUMN cobra TINYINT(1) NOT NULL DEFAULT 1 COMMENT ''1 = puede recibir pagos en el domicilio'' AFTER activo', 'DO 0');
PREPARE cambio FROM @cambio; EXECUTE cambio; DEALLOCATE PREPARE cambio;

-- 5) CONTRATOS: clave de la operación, para que repetir la petición no cree otro contrato ni otro cargo.
SET @falta = (SELECT COUNT(*) = 0 FROM information_schema.columns
              WHERE table_schema = DATABASE() AND table_name = 'solicitud_contrato' AND column_name = 'clave');
SET @cambio = IF(@falta, 'ALTER TABLE solicitud_contrato
  ADD COLUMN clave VARCHAR(40) NULL COMMENT ''Identifica la petición que lo creó'', ADD UNIQUE KEY uk_solicitud_clave (clave)', 'DO 0');
PREPARE cambio FROM @cambio; EXECUTE cambio; DEALLOCATE PREPARE cambio;

-- 6) CARGOS: lo que el cliente debe por una instalación o una reparación.
--    El estado y el saldo los calcula la base, así nunca se contradicen con los importes.
--    Un reporte o un contrato solo puede tener un cargo (llaves únicas).
CREATE TABLE IF NOT EXISTS cargo (
  id_cargo           BIGINT        NOT NULL AUTO_INCREMENT,
  categoria          VARCHAR(12)   NOT NULL,
  fk_idempresa       BIGINT        NOT NULL,
  usuariofk          BIGINT        NULL COMMENT 'NULL mientras el contrato no se da de alta',
  ticketfk           BIGINT        NULL,
  solicitudfk        BIGINT        NULL,
  tecnicofk          BIGINT        NULL COMMENT 'Quien hizo el trabajo; no necesariamente quien cobra',
  creado_por         BIGINT        NULL COMMENT 'Empleado que registró el cargo',
  creado_tecnicofk   BIGINT        NULL COMMENT 'Técnico que registró el cargo',
  subtotal           DECIMAL(12,2) NOT NULL,
  descuento          DECIMAL(12,2) NOT NULL DEFAULT 0,
  descuento_motivo   VARCHAR(255)  NULL,
  descuento_autorizo VARCHAR(255)  NULL,
  es_garantia        TINYINT(1)    NOT NULL DEFAULT 0,
  garantia_monto     DECIMAL(12,2) NOT NULL DEFAULT 0 COMMENT 'Lo que cubrió la garantía; el precio original queda en subtotal',
  garantia_motivo    VARCHAR(255)  NULL,
  garantia_aplico    VARCHAR(255)  NULL,
  total              DECIMAL(12,2) NOT NULL,
  pagado             DECIMAL(12,2) NOT NULL DEFAULT 0,
  fecha_creacion     DATETIME      NOT NULL,
  fecha_cancelacion  DATETIME      NULL,
  cancelo            VARCHAR(255)  NULL,
  motivo_cancelacion VARCHAR(255)  NULL,
  saldo  DECIMAL(12,2) GENERATED ALWAYS AS (IF(fecha_cancelacion IS NULL, total - pagado, 0)) STORED,
  estado VARCHAR(12)   GENERATED ALWAYS AS (CASE
           WHEN fecha_cancelacion IS NOT NULL THEN 'CANCELADO' WHEN es_garantia = 1 THEN 'GARANTIA' WHEN total = 0 THEN 'SIN_COSTO'
           WHEN pagado >= total THEN 'PAGADO' WHEN pagado > 0 THEN 'PARCIAL' ELSE 'PENDIENTE' END) STORED,
  PRIMARY KEY (id_cargo),
  UNIQUE KEY uk_cargo_ticket (ticketfk),
  UNIQUE KEY uk_cargo_solicitud (solicitudfk),
  KEY idx_cargo_usuario (usuariofk, categoria, id_cargo),
  KEY idx_cargo_empresa (fk_idempresa, categoria, fecha_creacion),
  CONSTRAINT chk_cargo_categoria CHECK ((categoria = 'INSTALACION' AND solicitudfk IS NOT NULL AND ticketfk IS NULL)
                                     OR (categoria = 'TECNICO' AND ticketfk IS NOT NULL AND solicitudfk IS NULL AND usuariofk IS NOT NULL)),
  CONSTRAINT chk_cargo_importes CHECK (subtotal >= 0 AND descuento >= 0 AND garantia_monto >= 0
                                     AND total = subtotal - descuento - garantia_monto AND total >= 0 AND pagado >= 0 AND pagado <= total),
  CONSTRAINT chk_cargo_garantia CHECK (es_garantia = 0 OR (total = 0 AND garantia_motivo IS NOT NULL AND garantia_aplico IS NOT NULL)),
  CONSTRAINT chk_cargo_descuento CHECK (descuento = 0 OR (descuento_motivo IS NOT NULL AND descuento_autorizo IS NOT NULL)),
  CONSTRAINT chk_cargo_registro CHECK ((creado_por IS NULL) <> (creado_tecnicofk IS NULL)),
  CONSTRAINT fk_cargo_empresa   FOREIGN KEY (fk_idempresa)     REFERENCES empresa (id_empresa),
  CONSTRAINT fk_cargo_usuario   FOREIGN KEY (usuariofk)        REFERENCES usuario (id_usuario),
  CONSTRAINT fk_cargo_ticket    FOREIGN KEY (ticketfk)         REFERENCES ticket (id_ticket),
  CONSTRAINT fk_cargo_solicitud FOREIGN KEY (solicitudfk)      REFERENCES solicitud_contrato (id_solicitud),
  CONSTRAINT fk_cargo_tecnico   FOREIGN KEY (tecnicofk)        REFERENCES tecnico (id_tecnico),
  CONSTRAINT fk_cargo_creo      FOREIGN KEY (creado_por)       REFERENCES cliente (id),
  CONSTRAINT fk_cargo_creo_tec  FOREIGN KEY (creado_tecnicofk) REFERENCES tecnico (id_tecnico)
);

-- 7) DESGLOSE: copia del concepto y del precio de ese día. Cambiar el catálogo no lo altera.
CREATE TABLE IF NOT EXISTS cargo_detalle (
  id                  BIGINT        NOT NULL AUTO_INCREMENT,
  cargofk             BIGINT        NOT NULL,
  tipo_fallofk        BIGINT        NULL,
  cargo_instalacionfk BIGINT        NULL,
  concepto            VARCHAR(120)  NOT NULL,
  cantidad            INT           NOT NULL,
  precio_unitario     DECIMAL(12,2) NOT NULL,
  subtotal            DECIMAL(12,2) NOT NULL,
  observaciones       VARCHAR(255)  NULL,
  PRIMARY KEY (id),
  KEY idx_cargo_detalle_cargo (cargofk),
  CONSTRAINT chk_cargo_detalle CHECK (cantidad > 0 AND precio_unitario >= 0 AND subtotal = cantidad * precio_unitario),
  CONSTRAINT fk_cargo_detalle_cargo       FOREIGN KEY (cargofk)             REFERENCES cargo (id_cargo),
  CONSTRAINT fk_cargo_detalle_fallo       FOREIGN KEY (tipo_fallofk)        REFERENCES tipo_fallo (id_tipo_fallo),
  CONSTRAINT fk_cargo_detalle_instalacion FOREIGN KEY (cargo_instalacionfk) REFERENCES cargo_instalacion (id_cargo_instalacion)
);

-- 8) PAGOS de instalaciones y servicios técnicos. Nunca se borran: se marcan como cancelados.
CREATE TABLE IF NOT EXISTS pago_adicional (
  id_pago            BIGINT        NOT NULL AUTO_INCREMENT,
  categoria          VARCHAR(12)   NOT NULL,
  fk_idempresa       BIGINT        NOT NULL,
  usuariofk          BIGINT        NULL,
  solicitudfk        BIGINT        NULL COMMENT 'Contrato, cuando se cobró antes del alta',
  monto              DECIMAL(12,2) NOT NULL,
  saldo_anterior     DECIMAL(12,2) NOT NULL COMMENT 'Lo que debía de esa categoría antes de pagar',
  metodofk           INT           NOT NULL,
  referencia         VARCHAR(80)   NULL,
  concepto           VARCHAR(500)  NOT NULL,
  recibido_por       BIGINT        NULL COMMENT 'Empleado que recibió el dinero',
  recibido_tecnicofk BIGINT        NULL COMMENT 'Técnico que recibió el dinero',
  recibio            VARCHAR(255)  NOT NULL COMMENT 'Su nombre en ese momento',
  fecha              DATETIME      NOT NULL,
  clave              VARCHAR(40)   NOT NULL COMMENT 'Identifica la petición: repetirla no cobra dos veces',
  estado             VARCHAR(12)   NOT NULL DEFAULT 'APLICADO',
  cancelacion_motivo VARCHAR(255)  NULL,
  cancelacion_pidio  VARCHAR(255)  NULL,
  cancelacion_fecha  DATETIME      NULL,
  resolvio           VARCHAR(255)  NULL,
  fecha_resolucion   DATETIME      NULL,
  PRIMARY KEY (id_pago),
  UNIQUE KEY uk_pago_adicional_clave (clave),
  KEY idx_pago_adicional_corte (fk_idempresa, fecha, categoria),
  KEY idx_pago_adicional_usuario (usuariofk, categoria, fecha),
  KEY idx_pago_adicional_estado (fk_idempresa, estado),
  CONSTRAINT chk_pago_adicional CHECK (monto > 0 AND categoria IN ('INSTALACION','TECNICO') AND estado IN ('APLICADO','EN_REVISION','CANCELADO')),
  CONSTRAINT chk_pago_adicional_recibio CHECK ((recibido_por IS NULL) <> (recibido_tecnicofk IS NULL)),
  CONSTRAINT fk_pago_adicional_empresa   FOREIGN KEY (fk_idempresa)       REFERENCES empresa (id_empresa),
  CONSTRAINT fk_pago_adicional_usuario   FOREIGN KEY (usuariofk)          REFERENCES usuario (id_usuario),
  CONSTRAINT fk_pago_adicional_solicitud FOREIGN KEY (solicitudfk)        REFERENCES solicitud_contrato (id_solicitud),
  CONSTRAINT fk_pago_adicional_metodo    FOREIGN KEY (metodofk)           REFERENCES metodo_pago (id_metodo_pago),
  CONSTRAINT fk_pago_adicional_recibio   FOREIGN KEY (recibido_por)       REFERENCES cliente (id),
  CONSTRAINT fk_pago_adicional_tecnico   FOREIGN KEY (recibido_tecnicofk) REFERENCES tecnico (id_tecnico)
);

-- Un pago puede cubrir varios cargos (por ejemplo, una deuda anterior y la reparación de hoy).
CREATE TABLE IF NOT EXISTS pago_adicional_cargo (
  pagofk  BIGINT        NOT NULL,
  cargofk BIGINT        NOT NULL,
  monto   DECIMAL(12,2) NOT NULL,
  PRIMARY KEY (pagofk, cargofk),
  KEY idx_pago_adicional_cargo (cargofk),
  CONSTRAINT chk_pago_adicional_cargo CHECK (monto > 0),
  CONSTRAINT fk_pago_adicional_cargo_pago  FOREIGN KEY (pagofk)  REFERENCES pago_adicional (id_pago),
  CONSTRAINT fk_pago_adicional_cargo_cargo FOREIGN KEY (cargofk) REFERENCES cargo (id_cargo)
);

-- 9) AUDITORÍA: quién cambió qué y cuándo (precios, cargos, descuentos, garantías, pagos y cancelaciones)
CREATE TABLE IF NOT EXISTS auditoria_financiera (
  id           BIGINT       NOT NULL AUTO_INCREMENT,
  fk_idempresa BIGINT       NOT NULL,
  entidad      VARCHAR(20)  NOT NULL,
  entidad_id   BIGINT       NOT NULL,
  accion       VARCHAR(30)  NOT NULL,
  detalle      JSON         NULL,
  actor        VARCHAR(255) NOT NULL,
  clientefk    BIGINT       NULL,
  tecnicofk    BIGINT       NULL,
  fecha        DATETIME     NOT NULL,
  PRIMARY KEY (id),
  KEY idx_auditoria (fk_idempresa, entidad, entidad_id, id),
  CONSTRAINT fk_auditoria_empresa FOREIGN KEY (fk_idempresa) REFERENCES empresa (id_empresa)
);

-- 10) REVISIÓN: debe decir 8 tablas y 0 reportes sin incidencia.
SELECT (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name IN
         ('cargo_instalacion','precio_servicio','ticket_incidencia','cargo','cargo_detalle','pago_adicional','pago_adicional_cargo','auditoria_financiera')) AS tablas_nuevas,
       (SELECT COUNT(*) FROM ticket k WHERE k.tipo_fallofk IS NOT NULL
         AND NOT EXISTS (SELECT 1 FROM ticket_incidencia i WHERE i.ticketfk = k.id_ticket)) AS reportes_sin_incidencia;

-- Los reportes cerrados antes de esta versión no tienen cargo. El sistema los muestra
-- como "Sin información de cobro": no se dan por gratuitos ni por garantía.

-- Agregar servicios al catálogo global (opcional; revisa antes que no exista uno parecido):
-- INSERT INTO tipo_fallo (descripcion) VALUES ('Cambio de módem'), ('Cambio de conector'), ('Reparación de fibra óptica');
