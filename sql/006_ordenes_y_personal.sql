-- =====================================================================
-- LEOVISION · Cargos fijos, visitas reagendadas, seguimientos y personal
-- Ejecutar DESPUÉS de 005 y ANTES de publicar la nueva versión del servicio.
-- No borra nada. Se puede volver a ejecutar sin duplicar ni pisar lo que ya configuraste.
-- =====================================================================

SET NAMES utf8mb4;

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

-- 6) REVISIÓN: debe decir 7 columnas, 1 tabla y 0 pagos sin responsable.
--    "administradores_de_baja": desde esta versión ya no podrán iniciar sesión. Si alguno sigue trabajando, reactívalo en su tarjeta.
SELECT (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = DATABASE() AND
         (table_name, column_name) IN (('precio_servicio','fijo'), ('cargo_instalacion','fijo'), ('cliente','edita_cargos'), ('ticket','ticket_padrefk'),
          ('ticket','sin_costo'), ('ticket','fecha_programada'), ('pago_adicional','corte_de'))) AS columnas_nuevas,
       (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = 'ticket_reagenda') AS tabla_nueva,
       (SELECT COUNT(*) FROM pago_adicional WHERE corte_de IS NULL) AS pagos_sin_responsable,
       (SELECT COALESCE(GROUP_CONCAT(CONCAT(nombre, ' ', apellidos) SEPARATOR ', '), 'ninguno') FROM cliente WHERE puestofk = 1 AND activo = 1) AS administradores_de_baja;
