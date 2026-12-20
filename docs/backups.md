# Copias de Seguridad Automáticas

El backend incluye un servicio de copias de seguridad automáticas que ejecuta `pg_dump` periódicamente contra la base de datos PostgreSQL (Aiven) y almacena los dumps en el backend de almacenamiento configurado.

## Arquitectura

El servicio de backup (`internal/domain/services/backup_service.go`) se ejecuta como una goroutine dentro del proceso principal de la API. Al arrancar:

1. Consulta el backup más reciente en el almacenamiento. Si no hay ninguno o tiene más antigüedad que `BACKUP_INTERVAL`, realiza un backup inmediato. Si es más reciente, no hace nada y programa el siguiente para cuando se cumpla el intervalo. Así un arranque en frío de Cloud Run no lanza un `pg_dump` cada vez
2. Programa backups periódicos según el intervalo configurado
3. Limpia backups antiguos según la política de retención

Cada backup genera un archivo con formato `backup_{environment}_{timestamp}.dump` usando `pg_dump` en formato custom (`-F c`).

## Backends de almacenamiento

El servicio soporta dos backends de almacenamiento, configurados mediante la variable `BACKUP_STORAGE_TYPE`:

### Filesystem (`filesystem`)

Guarda los dumps en una ruta local. Esta ruta puede apuntar a una carpeta sincronizada con Google Drive, lo que permite tener copias de seguridad en la nube sin coste adicional.

**Variable de configuración:** `BACKUP_DIR`

Ejemplo de ruta (ajusta usuario y cuenta de Google Drive):
```
BACKUP_DIR=/Users/tu_usuario/Library/CloudStorage/GoogleDrive-tu_cuenta@gmail.com/My Drive/asam-db-backups
```

### Google Cloud Storage (`gcs`)

Sube los dumps a un bucket de Google Cloud Storage. Requiere autenticación con GCP (Application Default Credentials o cuenta de servicio).

**Variables de configuración:**
- `BACKUP_GCS_BUCKET` — nombre del bucket (por defecto: `asam-db-backups`)
- `BACKUP_GCS_PREFIX` — prefijo opcional para organizar los backups dentro del bucket

> **Nota:** Para la capa gratuita de GCS (5 GB), crear el bucket en región US.

## Variables de entorno

| Variable | Descripción | Valor por defecto |
|---|---|---|
| `BACKUP_ENABLED` | Habilitar/deshabilitar backups automáticos | `false` |
| `BACKUP_INTERVAL` | Intervalo entre backups | `24h` |
| `BACKUP_STORAGE_TYPE` | Backend de almacenamiento (`filesystem` o `gcs`) | `filesystem` |
| `BACKUP_DIR` | Ruta local para backups (solo filesystem) | Carpeta Google Drive |
| `BACKUP_GCS_BUCKET` | Nombre del bucket GCS | `asam-db-backups` |
| `BACKUP_GCS_PREFIX` | Prefijo dentro del bucket GCS | (vacío) |
| `BACKUP_MAX_RETENTION` | Numero maximo de backups a mantener (0 = deshabilitado) | `0` |
| `BACKUP_ENVIRONMENT` | Identificador de entorno en el nombre del archivo | `production` |

## Retención

Hay dos estrategias de retención:

1. **In-app** (`BACKUP_MAX_RETENTION > 0`): El servicio elimina los backups mas antiguos, manteniendo solo los N mas recientes.
2. **GCS Lifecycle Policies** (`BACKUP_MAX_RETENTION = 0`, recomendado para GCS): Se delega la limpieza a las políticas de ciclo de vida del bucket, lo que permite mayor flexibilidad (por ejemplo, mover a Nearline tras 30 días y eliminar tras 90).

## Backup diario programado (producción)

El backup al arrancar depende de que la API reciba tráfico: con `min-instances=0`, un día sin visitas no genera backup. Para garantizar uno diario a una hora sin uso existe un Cloud Run Job lanzado cada noche por un workflow de GitHub Actions:

- **Comando**: `./asam-backend backup` hace un único backup y termina con código distinto de cero si falla. Solo necesita las variables `DB_*` y `BACKUP_*` (no usa secretos JWT ni de correo).
- **Cloud Run Job** `asam-backend-backup`: lo crea y actualiza el job `Deploy Backup Job` de `cloud-run-deploy.yml` en cada despliegue, con la misma imagen que el servicio. Ese workflow no lo ejecuta.
- **Disparador**: `.github/workflows/backup.yml` ejecuta el job cada día a las 02:30 UTC con `gcloud run jobs execute --wait`. Si el backup falla, el workflow falla y GitHub avisa por correo. También se puede lanzar a mano desde la pestaña Actions (`Database Backup` → `Run workflow`).

Se usa un cron de GitHub Actions en lugar de Cloud Scheduler porque no requiere habilitar otra API ni permisos nuevos en GCP, reutiliza las credenciales de despliegue y da aviso de fallos sin configurar nada más. Dos límites a tener en cuenta: GitHub puede retrasar unos minutos la ejecución, y desactiva los cron tras 60 días sin actividad en el repositorio (se reactivan desde la pestaña Actions).

Comprobaciones:

```bash
gh run list --workflow=backup.yml --limit 5
gcloud run jobs executions list --job=asam-backend-backup --region=europe-west1 --limit=5
gcloud storage ls -l gs://mutuaasam-backups/production/ | tail -5
```

Con el backup nocturno en marcha, la comprobación al arrancar la API encuentra siempre un backup de menos de 24 h y no hace nada. Sigue activa como red de seguridad por si el job falla.

## Backup manual

Para lanzar un backup a mano: `./asam-backend backup` en local, o el workflow `Database Backup` (`gh workflow run backup.yml`) en producción.

## Restaurar un backup

El dump está en formato custom, así que se restaura con `pg_restore`, no con `psql`. El servidor es PostgreSQL 17: usa las herramientas de la versión 17 o posterior. El dump se genera con `--no-owner --no-acl`: no contiene propietarios ni permisos, y todo lo restaurado pertenece al usuario que ejecuta `pg_restore`.

> **Atención:** los dumps contienen datos personales reales. Descárgalos en una carpeta temporal y bórralos al terminar.

### Probar un backup en local

Restaura el último backup en un PostgreSQL desechable, sin red ni puertos publicados. No toca producción y solo necesita Docker y `gcloud`. Conviene hacerlo de vez en cuando: que el backup se cree no garantiza que se pueda restaurar.

1. Descarga el último backup:

   ```bash
   RESTORE_DIR=$(mktemp -d)
   BACKUP=$(gcloud storage ls 'gs://mutuaasam-backups/production/*.dump' | sort | tail -1)
   gcloud storage cp "$BACKUP" "$RESTORE_DIR/backup.dump"
   ```

2. Arranca el PostgreSQL desechable y espera a que acepte conexiones:

   ```bash
   docker run -d --rm --name asam-restore-test --network none \
     -e POSTGRES_PASSWORD=restore postgres:17-alpine
   until docker exec asam-restore-test pg_isready -h 127.0.0.1 -U postgres; do sleep 1; done
   ```

3. Restaura. Con `--exit-on-error`, cualquier fallo corta la restauración y devuelve un código distinto de cero:

   ```bash
   docker exec asam-restore-test createdb -U postgres asam_restore
   docker exec -i asam-restore-test pg_restore -U postgres -d asam_restore \
     --no-owner --no-acl --exit-on-error < "$RESTORE_DIR/backup.dump"
   ```

4. Comprueba el resultado. `version` debe ser la última migración de `migrations/` cuando se hizo el backup, y `dirty` debe ser `f`:

   ```bash
   docker exec -i asam-restore-test psql -U postgres -d asam_restore <<'SQL'
   SELECT version, dirty FROM schema_migrations;
   SELECT 'members' AS tabla, count(*) FROM members
   UNION ALL SELECT 'families', count(*) FROM families
   UNION ALL SELECT 'familiars', count(*) FROM familiars
   UNION ALL SELECT 'payments', count(*) FROM payments
   UNION ALL SELECT 'cash_flows', count(*) FROM cash_flows;
   SQL
   ```

5. Borra el contenedor y la copia local:

   ```bash
   docker stop asam-restore-test
   rm -r "$RESTORE_DIR"
   ```

### Recuperar producción

> Este procedimiento **no se ha ensayado** de principio a fin. Antes de usarlo, valora restaurar desde los backups de Aiven, que pueden ser más recientes.

Restaura siempre en una base de datos **nueva y vacía**, nunca encima de la actual: así la original queda intacta y se puede volver atrás.

1. Prueba antes el backup en local con los pasos anteriores.
2. Crea una base de datos vacía en Aiven.
3. Restaura en ella con el mismo usuario que usa la API (secreto `db-user`), para que sea el propietario de las tablas. Aiven solo acepta conexiones cifradas, igual que la API (`DB_SSL_MODE=require`). `pg_restore` pedirá la contraseña:

   ```bash
   PGSSLMODE=require pg_restore -h <host> -p <puerto> -U <usuario> -d <base-nueva> \
     --no-owner --no-acl --exit-on-error "$RESTORE_DIR/backup.dump"
   ```

   El dump crea las extensiones `uuid-ossp` y `pgcrypto`. La prueba en local se hace como superusuario y el usuario de Aiven no lo es, así que este es el punto donde la restauración real puede comportarse distinto. Si `pg_restore` se detiene en una sentencia sobre una extensión, no sigas sobre esa base a medias: bórrala, créala de nuevo y repite sin `--exit-on-error`, revisando uno a uno los errores que muestre.

4. Comprueba los datos con las consultas del paso 4 anterior.
5. Añade una versión nueva al secreto `db-name` de Secret Manager con el nombre de la base nueva (y a `db-host`, `db-port`, `db-user` y `db-password` si también cambian). El servicio y el job de backup leen la versión `latest` de esos secretos al arrancar cada instancia: desde este momento, cualquier instancia nueva usa ya la base restaurada, mientras que las que estén en marcha siguen en la antigua. Haz el paso siguiente a continuación, sin esperar.
6. Vuelve a desplegar la versión que estaba en producción, para que todas las instancias pasen a la base nueva. Sin migraciones: el dump ya incluye el esquema y la tabla `schema_migrations`.

   ```bash
   gh workflow run cloud-run-deploy.yml -f image_tag=<versión> -f run_migrations=false
   ```
7. Comprueba que `/health` devuelve `database: healthy` y que los datos son los esperados en la aplicación.

Lo escrito en la base de datos después del backup se pierde.

## Notas sobre Aiven

Aiven proporciona sus propios backups automáticos diarios con retención configurable según el plan contratado. Los backups descritos en este documento son **complementarios** y proporcionan una copia adicional bajo nuestro control, util para:

- Tener backups fuera de la infraestructura de Aiven
- Poder restaurar en un entorno local o en otro proveedor
- Cumplir políticas de retención propias
