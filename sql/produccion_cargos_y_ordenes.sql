-- =====================================================================
-- LEOVISION · SQL ÚNICO PARA PRODUCCIÓN (reúne 004, 005 y 006)
-- 1. Respalda la base.  2. Elige la base de producción.  3. Ejecuta el archivo completo.
-- Hazlo ANTES de publicar las nuevas versiones.
-- No borra nada. Si ya habías corrido alguna parte, esa se salta sola.
-- =====================================================================

SET NAMES utf8mb4;

-- =====================================================================
-- PARTE A · Permiso de cobradores para asignar técnicos (004)
-- =====================================================================

-- 1) PERMISO: 1 = el cobrador puede elegir técnico al levantar un reporte o contrato.
--    Lo otorga el administrador. Nadie lo tiene al empezar.
SET @falta = (SELECT COUNT(*) = 0 FROM information_schema.columns
              WHERE table_schema = DATABASE() AND table_name = 'cliente' AND column_name = 'asigna_tecnico');
SET @cambio = IF(@falta, 'ALTER TABLE cliente
  ADD COLUMN asigna_tecnico TINYINT NOT NULL DEFAULT 0 COMMENT ''1 = puede asignar técnico al levantar un reporte o contrato''', 'DO 0');
PREPARE cambio FROM @cambio;
EXECUTE cambio;
DEALLOCATE PREPARE cambio;

-- =====================================================================
-- PARTE B · Cargos, pagos y auditoría (005)
-- =====================================================================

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

-- =====================================================================
-- PARTE C · Cargos fijos, visitas, seguimientos y corte (006)
-- =====================================================================

-- 1) CARGOS FIJOS: los que el técnico no puede quitar. Cada empresa decide cuáles.
SET @falta = (SELECT COUNT(*) = 0 FROM information_schema.columns
              WHERE table_schema = DATABASE() AND table_name = 'precio_servicio' AND column_name = 'fijo');
SET @cambio = IF(@falta, 'ALTER TABLE precio_servicio
  ADD COLUMN fijo TINYINT(1) NOT NULL DEFAULT 0 COMMENT ''1 = el técnico no lo puede quitar'' AFTER precio', 'DO 0');
PREPARE cambio FROM @cambio; EXECUTE cambio; DEALLOCATE PREPARE cambio;

-- El cambio de domicilio empieza como fijo en todas las empresas. Solo la primera vez: después manda lo que elijas en la pantalla.
SET @cambio = IF(@falta, 'INSERT INTO precio_servicio (fk_idempresa, tipo_fallofk, precio, fijo, actualizado_por, fecha_creacion, fecha_actualizacion)
  SELECT p.fk_idempresa, f.id_tipo_fallo, NULL, 1, MIN(p.id), NOW(), NOW()
  FROM cliente p JOIN tipo_fallo f ON f.descripcion LIKE ''Cambio de domicilio%''
  WHERE p.puestofk = 3 AND p.fk_idempresa IS NOT NULL GROUP BY p.fk_idempresa, f.id_tipo_fallo
  ON DUPLICATE KEY UPDATE fijo = 1', 'DO 0');
PREPARE cambio FROM @cambio; EXECUTE cambio; DEALLOCATE PREPARE cambio;

-- En instalaciones empieza en 1, que es como ya funcionaba: el técnico no cambia un costo ya definido.
SET @falta = (SELECT COUNT(*) = 0 FROM information_schema.columns
              WHERE table_schema = DATABASE() AND table_name = 'cargo_instalacion' AND column_name = 'fijo');
SET @cambio = IF(@falta, 'ALTER TABLE cargo_instalacion
  ADD COLUMN fijo TINYINT(1) NOT NULL DEFAULT 1 COMMENT ''1 = el técnico no lo puede cambiar por otro'' AFTER precio', 'DO 0');
PREPARE cambio FROM @cambio; EXECUTE cambio; DEALLOCATE PREPARE cambio;

-- 2) PERMISO: el dueño decide qué administradores cambian los cargos adicionales. Empieza activo.
SET @falta = (SELECT COUNT(*) = 0 FROM information_schema.columns
              WHERE table_schema = DATABASE() AND table_name = 'cliente' AND column_name = 'edita_cargos');
SET @cambio = IF(@falta, 'ALTER TABLE cliente
  ADD COLUMN edita_cargos TINYINT NOT NULL DEFAULT 1 COMMENT ''Administrador: 1 = puede cambiar los cargos adicionales, 0 = solo los consulta''', 'DO 0');
PREPARE cambio FROM @cambio; EXECUTE cambio; DEALLOCATE PREPARE cambio;

-- 3) TICKETS: de cuál nació, si se cobra y para cuándo quedó agendado.
SET @falta = (SELECT COUNT(*) = 0 FROM information_schema.columns
              WHERE table_schema = DATABASE() AND table_name = 'ticket' AND column_name = 'ticket_padrefk');
SET @cambio = IF(@falta, 'ALTER TABLE ticket
  ADD COLUMN ticket_padrefk BIGINT NULL COMMENT ''Ticket cerrado al que da seguimiento'' AFTER fk_idempresa,
  ADD COLUMN sin_costo TINYINT(1) NOT NULL DEFAULT 0 COMMENT ''1 = seguimiento por el mismo fallo: lo reportado no se vuelve a cobrar'' AFTER ticket_padrefk,
  ADD COLUMN fecha_programada DATE NULL COMMENT ''Día de la próxima visita'' AFTER estado,
  ADD COLUMN horario_programado VARCHAR(10) NULL COMMENT ''MANANA, TARDE o NULL = cualquier hora'' AFTER fecha_programada,
  ADD KEY idx_ticket_padre (ticket_padrefk),
  ADD CONSTRAINT fk_ticket_padre FOREIGN KEY (ticket_padrefk) REFERENCES ticket (id_ticket)', 'DO 0');
PREPARE cambio FROM @cambio; EXECUTE cambio; DEALLOCATE PREPARE cambio;

-- 4) VISITAS REAGENDADAS: una fila por cada vez que la orden no se pudo atender y se movió de día.
CREATE TABLE IF NOT EXISTS ticket_reagenda (
  id              BIGINT       NOT NULL AUTO_INCREMENT,
  ticketfk        BIGINT       NOT NULL,
  tecnicofk       BIGINT       NULL COMMENT 'Técnico que la tenía en ese momento',
  estado_anterior VARCHAR(12)  NOT NULL COMMENT 'Hasta dónde llegó la visita',
  motivo          VARCHAR(60)  NOT NULL,
  nota            VARCHAR(500) NULL,
  fecha_nueva     DATE         NOT NULL,
  horario_nuevo   VARCHAR(10)  NULL,
  actor           VARCHAR(255) NOT NULL,
  fecha           DATETIME     NOT NULL,
  PRIMARY KEY (id),
  KEY idx_ticket_reagenda (ticketfk, id),
  CONSTRAINT chk_ticket_reagenda_horario CHECK (horario_nuevo IS NULL OR horario_nuevo IN ('MANANA','TARDE')),
  CONSTRAINT fk_ticket_reagenda_ticket  FOREIGN KEY (ticketfk)  REFERENCES ticket (id_ticket),
  CONSTRAINT fk_ticket_reagenda_tecnico FOREIGN KEY (tecnicofk) REFERENCES tecnico (id_tecnico)
);

-- 5) CORTE DE CAJA: a la cuenta de quién se suma cada pago. Lo que cobra un técnico se suma a quien levantó la orden.
--    Si la levantó el dueño o llegó por la página web, se suma al administrador del técnico.
SET @falta = (SELECT COUNT(*) = 0 FROM information_schema.columns
              WHERE table_schema = DATABASE() AND table_name = 'pago_adicional' AND column_name = 'corte_de');
SET @cambio = IF(@falta, 'ALTER TABLE pago_adicional
  ADD COLUMN corte_de BIGINT NULL COMMENT ''Administrador o cobrador que responde por este dinero en el corte'' AFTER recibio,
  ADD KEY idx_pago_adicional_corte_de (corte_de, fecha),
  ADD CONSTRAINT fk_pago_adicional_corte FOREIGN KEY (corte_de) REFERENCES cliente (id)', 'DO 0');
PREPARE cambio FROM @cambio; EXECUTE cambio; DEALLOCATE PREPARE cambio;

UPDATE pago_adicional p LEFT JOIN tecnico t ON t.id_tecnico = p.recibido_tecnicofk
SET p.corte_de = COALESCE(p.recibido_por,
  (SELECT c.id FROM pago_adicional_cargo z JOIN cargo g ON g.id_cargo = z.cargofk
     LEFT JOIN ticket k ON k.id_ticket = g.ticketfk LEFT JOIN solicitud_contrato s ON s.id_solicitud = g.solicitudfk
     JOIN cliente c ON c.id = COALESCE(k.creado_por, s.levantado_por) AND c.puestofk IN (1, 2)
   WHERE z.pagofk = p.id_pago ORDER BY z.cargofk DESC LIMIT 1),
  t.administrador_fk)
WHERE p.corte_de IS NULL;

-- =====================================================================
-- REVISIÓN: debe decir 11 columnas, 9 tablas y 0 pagos sin responsable.
-- Las personas "de baja" no podrán iniciar sesión con la nueva versión. Si alguna sigue trabajando, hay que reactivarla.
-- =====================================================================
SELECT (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = DATABASE() AND
         (table_name, column_name) IN (('cliente','asigna_tecnico'), ('ticket','diagnostico'), ('tecnico','cobra'), ('solicitud_contrato','clave'), ('precio_servicio','fijo'), ('cargo_instalacion','fijo'), ('cliente','edita_cargos'), ('ticket','ticket_padrefk'),
          ('ticket','sin_costo'), ('ticket','fecha_programada'), ('pago_adicional','corte_de'))) AS columnas_nuevas,
       (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name IN
         ('cargo_instalacion','precio_servicio','ticket_incidencia','cargo','cargo_detalle','pago_adicional','pago_adicional_cargo','auditoria_financiera','ticket_reagenda')) AS tablas_nuevas,
       (SELECT COUNT(*) FROM pago_adicional WHERE corte_de IS NULL) AS pagos_sin_responsable,
       (SELECT COALESCE(GROUP_CONCAT(CONCAT(nombre, ' ', apellidos) SEPARATOR ', '), 'ninguno') FROM cliente WHERE puestofk = 2 AND activo = 1) AS cobradores_de_baja,
       (SELECT COALESCE(GROUP_CONCAT(CONCAT(nombre, ' ', apellidos) SEPARATOR ', '), 'ninguno') FROM cliente WHERE puestofk = 1 AND activo = 1) AS administradores_de_baja;
