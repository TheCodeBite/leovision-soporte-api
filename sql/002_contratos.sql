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
