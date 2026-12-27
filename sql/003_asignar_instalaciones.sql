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
