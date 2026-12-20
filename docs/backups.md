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

El backup al arrancar depende de que la API reciba tráfico: con `min-instances=0`, un día sin visitas no genera backup. Para garantizar uno diario a una hora sin uso existe un Cloud Run Job lanzado por Cloud Scheduler:

- **Comando**: `./asam-backend backup` hace un único backup y termina con código distinto de cero si falla. Solo necesita las variables `DB_*` y `BACKUP_*` (no usa secretos JWT ni de correo).
- **Cloud Run Job** `asam-backend-backup`: lo crea y actualiza el job `Deploy Backup Job` de `cloud-run-deploy.yml` en cada despliegue, con la misma imagen que el servicio. El workflow no lo ejecuta.
- **Cloud Scheduler** `asam-backend-backup-daily`: se crea una sola vez a mano (no lo gestiona el workflow):

```bash
PROJECT_ID=$(gcloud config get-value project)
PROJECT_NUMBER=$(gcloud projects describe "$PROJECT_ID" --format='value(projectNumber)')

gcloud scheduler jobs create http asam-backend-backup-daily \
  --location=europe-west1 \
  --schedule="30 3 * * *" \
  --time-zone="Europe/Madrid" \
  --uri="https://run.googleapis.com/v2/projects/${PROJECT_ID}/locations/europe-west1/jobs/asam-backend-backup:run" \
  --http-method=POST \
  --oauth-service-account-email="${PROJECT_NUMBER}-compute@developer.gserviceaccount.com"
```

La cuenta de servicio indicada necesita permiso para ejecutar el job (`roles/run.invoker` sobre el job, o `roles/run.developer`).

Comprobaciones:

```bash
gcloud run jobs execute asam-backend-backup --region=europe-west1 --wait   # backup manual
gcloud run jobs executions list --job=asam-backend-backup --region=europe-west1 --limit=5
gcloud scheduler jobs describe asam-backend-backup-daily --location=europe-west1
```

Con el backup nocturno en marcha, la comprobación al arrancar la API encuentra siempre un backup de menos de 24 h y no hace nada. Sigue activa como red de seguridad por si el job falla.

## Backup manual

Para lanzar un backup a mano: `./asam-backend backup` en local, o `gcloud run jobs execute asam-backend-backup --region=europe-west1 --wait` en producción.

## Notas sobre Aiven

Aiven proporciona sus propios backups automáticos diarios con retención configurable según el plan contratado. Los backups descritos en este documento son **complementarios** y proporcionan una copia adicional bajo nuestro control, util para:

- Tener backups fuera de la infraestructura de Aiven
- Poder restaurar en un entorno local o en otro proveedor
- Cumplir políticas de retención propias
