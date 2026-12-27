-- =====================================================================
-- LEOVISION · Permiso para asignar técnicos y bajas de cobradores
-- Ejecutar DESPUÉS de 003 y ANTES de publicar la nueva versión del servicio.
-- Solo agrega una columna a "cliente". Se puede volver a ejecutar sin duplicar.
-- =====================================================================

SET NAMES utf8mb4;

-- 1) PERMISO: 1 = el cobrador puede elegir técnico al levantar un reporte o contrato.
--    Lo otorga el administrador. Nadie lo tiene al empezar.
SET @falta = (SELECT COUNT(*) = 0 FROM information_schema.columns
              WHERE table_schema = DATABASE() AND table_name = 'cliente' AND column_name = 'asigna_tecnico');
SET @cambio = IF(@falta, 'ALTER TABLE cliente
  ADD COLUMN asigna_tecnico TINYINT NOT NULL DEFAULT 0 COMMENT ''1 = puede asignar técnico al levantar un reporte o contrato''', 'DO 0');
PREPARE cambio FROM @cambio;
EXECUTE cambio;
DEALLOCATE PREPARE cambio;

-- 2) REVISIÓN: la baja usa la columna "activo" que ya existe (0 = activo, 1 = dado de baja).
--    Estos cobradores YA están dados de baja y no podrán iniciar sesión con la nueva versión.
--    Si alguno sigue trabajando, el administrador lo reactiva desde Cobradores.
SELECT id, numero_empleado, nombre, apellidos, administrador_fk
FROM cliente WHERE puestofk = 2 AND activo = 1 ORDER BY nombre;
