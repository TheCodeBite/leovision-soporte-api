# leovision-soporte-api

Microservicio de técnicos, reportes (tickets) y contratos de LeovisionTV. Está hecho en Go, usa la misma base MySQL que `leovisionTV-API` y no la reemplaza: los clientes, colonias y colaboradores se leen de las tablas que ya existen.

## Levantarlo en tu computadora

1. **Crea las tablas** en tu base local. En DataGrip, con tu base local elegida, ejecuta completos y en orden `sql/001_soporte_tecnico.sql`, `sql/002_contratos.sql`, `sql/003_asignar_instalaciones.sql` y `sql/004_cobradores.sql`. Se pueden ejecutar más de una vez sin duplicar nada.
2. **Instala Go 1.24 o más nuevo** (https://go.dev/dl). Compruébalo con `go version`.
3. **Revisa el archivo `.env`.** Copia `.env.example` como `.env` y llena `TOKEN_KEY` (cópiala de `SECRET_KEY` en `TokenEncryptionUtil.java`) y `SESION_SECRETO` (32 caracteres al azar o más). `DB_NAME` debe ser el nombre de tu base local.
4. **Arranca el servicio** desde esta carpeta:

   ```
   go run .
   ```

   Debe responder `http://localhost:8081/leovision-soporte/salud`.
5. **Arranca `leovisionTV-API`** apuntando a la misma base. No hay que tocar los `.properties`; en PowerShell:

   ```
   $env:DB_HOST="127.0.0.1"; $env:DB_PORT="3306"; $env:DB_NAME="leovisiontv"; $env:DB_USER="root"; $env:DB_PASSWORD=""
   .\mvnw spring-boot:run
   ```

   En IntelliJ, las mismas variables van en *Run > Edit Configurations > Environment variables*.
6. **Arranca el frontend** con `npm start` y entra a `http://localhost:4200`.

## Variables

| Variable | Para qué sirve |
| --- | --- |
| `DB_HOST`, `DB_PORT`, `DB_NAME`, `DB_USER`, `DB_PASSWORD` | Los mismos valores que usa `leovisionTV-API` |
| `PORT` | Puerto del servicio. Railway lo asigna solo |
| `CORS_ORIGENES` | Direcciones del frontend permitidas, separadas por coma y sin `/` final |
| `TOKEN_KEY` | La misma `SECRET_KEY` de `TokenEncryptionUtil.java`. Si cambia allá, cambia aquí |
| `EMPRESA_PUBLICA` | Opcional. `id_empresa` que recibe los contratos de la página web. Vacía, usa la empresa que se llama Leovision o la única que exista |
| `SESION_SECRETO` | Texto aleatorio de 32 caracteres o más. Si lo cambias, todos los técnicos vuelven a iniciar sesión |

## Subirlo a Railway

1. Respalda la base y ejecuta en ella los archivos de `sql/` en orden.
2. Sube esta carpeta a su propio repositorio. `.env` ya está en `.gitignore`.
3. Crea un servicio con ese repositorio y define las variables. Usa un `SESION_SECRETO` distinto al local.
4. Genera su dominio y escríbelo en `src/environments/soporte.ts` del frontend, en `PRODUCCION`.
5. Pon el dominio del frontend en `CORS_ORIGENES`.

## Reglas

- Solo el administrador (puesto 1) crea técnicos, les asigna colonias y reparte reportes. En su tablero ve únicamente sus colonias.
- Cobradores y administradores levantan reportes de clientes de sus colonias. El cobrador ve en su tablero solo los que él levantó.
- Por número, cualquiera consulta un ticket de su misma empresa, sin poder modificarlo si no le toca. Uno de otra empresa responde como si no existiera.
- Los cerrados se filtran por fecha de cierre: del día 1 al último del mes actual si no se indica otra cosa. Los abiertos siempre salen todos.
- Un reporte solo se asigna a un técnico activo que tenga esa colonia.
- Estados: `PENDIENTE` → `ASIGNADO` → `TOMADO` → `ATENDIENDO` → `CERRADO`. No se pueden saltar pasos y cada uno guarda su hora.
- Si el administrador cambia de técnico, el reporte vuelve a `ASIGNADO` y el cambio queda en `ticket_historial`.
- La sesión del técnico dura 24 horas exactas. Si lo desactivas, deja de funcionar al momento.

## Cobradores

- Solo su administrador los edita, les da el permiso de asignar técnicos (`cliente.asigna_tecnico = 1`) y los da de baja o reactiva.
- Con permiso, el cobrador elige técnico al levantar un reporte o contrato, entre los técnicos activos de su administrador. Después de guardar, solo el administrador lo cambia.
- La baja es lógica: `cliente.activo = 1` significa dado de baja (0 = activo). En `tecnico` es al revés: 1 = activo. No se borra nada.
- Quien está de baja no puede iniciar sesión y, si tenía una abierta, el servicio responde 423 y el panel la cierra.

## Contratos

- Se guardan en `solicitud_contrato`, aparte de los clientes. Los levantan administradores, cobradores, el dueño o el propio cliente desde la página.
- `levantado_por` vacío (NULL) significa que lo pidió el cliente.
- Estados: `PENDIENTE` → `ASIGNADO` → `TOMADO` → `ATENDIENDO` → `COMPLETADO`, o `CANCELADO`. Cada paso guarda su hora y queda en `solicitud_historial`.
- Solo el administrador asigna la instalación, y solo a sus técnicos activos. Aquí no se exige que el técnico tenga la colonia. Si lo cambia, vuelve a `ASIGNADO`.
- El alta la da el técnico asignado, cuando ya está en `ATENDIENDO`, o el administrador en cualquier momento. Solo el administrador cancela.
- El cobrador levanta contratos y ve el estado de los suyos. El dueño ve todos los de su empresa y las gráficas. Ninguno de los dos da seguimiento.
- Al dar el alta se crea el cliente en `usuario` y su servicio en `internet_servicio`, todo o nada. El contrato conserva el enlace en `usuariofk`.
- La página acepta 5 solicitudes por conexión cada 10 minutos y una pendiente por teléfono.

Los planes de la página salen de `plan_publico`. Para cambiar un precio:

```sql
UPDATE plan_publico SET precio = 320 WHERE nombre = 'Intermedio';
```

## Agregar tipos de fallo

```sql
INSERT INTO tipo_fallo (descripcion) VALUES ('Lentitud en el servicio');

-- Para ocultar uno sin borrar su historial:
UPDATE tipo_fallo SET activo = 0 WHERE descripcion = 'Lentitud en el servicio';
```
