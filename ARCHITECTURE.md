# Arquitectura de virtkeep

## 1. Principios

1. libvirt y QEMU determinan qué bloques han cambiado.
2. Restic almacena, cifra, deduplica, copia entre repositorios y libera espacio. virtkeep decide qué snapshots
   replicar y cuáles conservar para cada VM.
3. Cada snapshot es completo. No hay cadenas, deltas ni recolección de objetos propia; consolidar es borrar snapshots.
4. No depender de APIs internas ni del formato privado de Restic.
5. Un solo binario, sin CGO. Una dependencia nueva debe respetarlo.
6. Sin base de datos. libvirt sabe qué checkpoints hay y el repositorio sabe qué copias son válidas; el UUID de
   ejecución une ambos.

## 2. Vista general

```text
┌───────────────────────── hipervisor ─────────────────────────┐
│ libvirt ◄── socket Unix ──┐                                  │
│                           │                                  │
│ QEMU ── NBD, socket Unix ─► virtkeep ── FUSE ──► restic ─────┼──► repositorio
│                              (regiones, solo lectura)        │    local o remoto
└──────────────────────────────────────────────────────────────┘
```

La captura se ejecuta en el hipervisor. Necesita acceso a los sockets de libvirt y QEMU, a la NVRAM y al estado
del TPM, además de permiso para montar FUSE. Por defecto root usa `qemu:///system` y los demás usuarios
`qemu:///session`. Se puede mantener el repositorio y recuperar archivos desde otro equipo.

## 3. Componentes

### CLI

La CLI es el único punto de entrada. Cron o un timer del sistema lanza las copias continuas. En cada ejecución,
virtkeep decide por VM si se puede continuar con un incremental o hace falta un FULL.

| Comando | Función |
| --- | --- |
| `backup` | FULL o incremental, según corresponda |
| `consolidate` | Aplicar la retención y liberar espacio, solo sobre el repositorio |
| `prune` | Liberar el espacio no utilizado del repositorio tras borrados aplazados |
| `list` | Ver las VM del hipervisor y qué discos se pueden copiar |
| `repositories` | Identificar los repositorios y la protección de copias pendientes |
| `snapshots`, `status` | Listar puntos y comprobar la antigüedad de las copias |
| `inspect` | Consultar la consistencia obtenida, los discos, las regiones leídas y las omisiones de un punto |
| `mcp` | Atender consultas y, con `-allow-write`, ejecutar acciones |
| `browse`, `mount` | Navegar por los archivos de un punto en primer o segundo plano |
| `mounts`, `unmount` | Consultar las sesiones y cerrar una por su directorio |
| `restore` | Recuperar discos o la VM |
| `replicate` | Copiar a los repositorios secundarios lo que les falte |
| `verify`, `doctor` | Comprobar copias y entorno |
| `completion` | Escribir el guion que completa los comandos en Bash, a partir de la ayuda de cada uno |
| `version` | Mostrar la versión del binario |

### Configuración (`internal/config`)

Un fichero YAML. Las opciones de la línea de órdenes ganan al fichero, y el fichero al entorno:

- Las claves desconocidas o repetidas son un error, igual que las rutas relativas: dependerían de quién lance virtkeep.
- El socket de libvirt y los directorios del TPM y de trabajo requieren rutas absolutas también en la línea de
  órdenes ([ADR 19](docs/adr/0019-rutas-de-la-linea-de-ordenes.md)).
- Los valores vacíos de `-config` y `-secondary` son errores de uso
  ([ADR 12](docs/adr/0012-seleccion-explicita.md)).
- El destino `restic.repository` sustituye a `RESTIC_REPOSITORY` y `RESTIC_REPOSITORY_FILE`. Para
  heredar el destino del entorno se omite la clave. Un valor vacío o nulo podría desviar la copia o
  la consolidación a otro repositorio y se rechaza al leer el YAML
  ([ADR 23](docs/adr/0023-repositorio-principal-vacio.md)).
- `RESTIC_HOST` se ignora: ocultaría las copias de los demás equipos, y un repositorio sin ellas parecería vacío.
- Con varias VM, el fallo de una no impide copiar las demás. El código de salida es distinto de cero si falta alguna.

### Hipervisor (`internal/hypervisor`)

Adaptador sobre `digitalocean/go-libvirt`, que habla el protocolo RPC de libvirt sin `libvirt.so`. Se encarga de:

- Descubrir dominios, discos y capacidades. `status` y `doctor` avisan de los dominios locales que faltan en
  `machines` cuando hay VM configuradas. `exclude_machines` silencia avisos concretos.
- Resolver la ruta de los volúmenes de fichero locales para comprobar la identidad de la imagen.
- Iniciar y cerrar el backup (`DomainBackupBegin`, `DomainBackupGetXMLDesc`, `DomainAbortJob`).
- Gestionar checkpoints (`DomainListAllCheckpoints`, `DomainCheckpointDelete`).
- Coordinar freeze y thaw (`DomainFsfreeze`, `DomainFsthaw`).
- Leer el XML, la NVRAM y el estado del TPM.

La ruta del socket es configurable: cambia entre `libvirtd` y los demonios modulares (`virtqemud`).

### Captura (`internal/capture`)

Cliente NBD sobre `digitalocean/go-nbd`. NBD no es un flujo: el cliente consulta el estado de los bloques y lee los
rangos que quiere.

- `base:allocation` indica qué zonas no están asignadas y se leen como cero.
- `qemu:dirty-bitmap:<nombre>` indica qué bloques han cambiado desde el checkpoint.
- El export muestra el disco **completo** en el instante de la captura, así que también se puede leer la parte no
  modificada de una región.

Si el servidor no ofrece el contexto del bitmap, no se continúa como incremental.

### Árbol de regiones (`internal/regionfs`)

Sistema de ficheros FUSE de solo lectura con una entrada por región. Leer una región modificada devuelve datos; leer una
sin cambios devuelve **siempre** `EIO`, también a root. Si la región ya se copió al fichero de staging,
se lee por desplazamiento en el búfer de cada petición FUSE.

Tras la subida se separa el montaje del árbol de directorios de virtkeep. Si otro espacio de nombres conserva
una referencia, el cierre de la captura puede continuar sin esperar a que el núcleo libere esa referencia.

### Almacén (`internal/restic`)

Ejecuta `restic` con argumentos separados, salida JSON, cancelación y códigos de salida interpretados.

### Catálogo (`internal/catalog`)

Deduce del repositorio qué copias hay y de cuándo es la última de cada VM. Las VM se reconocen por su UUID, que está en
la etiqueta `vm`; el nombre que tenían al copiarlas está en `name`. Si varios hipervisores comparten repositorio, una VM
configurada solo cuenta en `status` las copias hechas desde su propio hipervisor, porque otra puede llamarse igual.
Para asociar las VM de la configuración con su historial, la CLI consulta el UUID en libvirt o lo deduce de los
nombres guardados en el repositorio ([ADR 8](docs/adr/0008-identidad-de-vm.md)).
Antes de calcular el estado, `status` y `get_status` comprueban que cada UUID local identificado tenga
un solo nombre configurado ([ADR 26](docs/adr/0026-identidad-unica-en-estado.md)).

### Asistentes de IA (`virtkeep mcp`)

Servidor MCP por la entrada y salida estándar, con el SDK oficial. Por defecto solo permite consultas.

| Consulta MCP | Orden equivalente |
| --- | --- |
| `list_machines`, `list_mounts`, `list_repositories` | `list`, `mounts`, `repositories` |
| `list_snapshots`, `inspect_snapshot`, `get_status` | `snapshots`, `inspect`, `status` |
| `preview_backup`, `preview_consolidation` | `backup -dry-run`, `consolidate -dry-run` |
| `doctor`, `get_version`, `get_completion` | `doctor` sin avisos, `version`, `completion bash` |

`list_repositories` identifica los secundarios y su política de protección de copias pendientes.
`list_snapshots`, `inspect_snapshot`, `get_status` y `preview_consolidation` admiten `secondary`.
Cada petición elige su repositorio sin cambiar el de las demás. Para consultar otro equipo se ejecuta por SSH.
El servidor no abre puertos de red. Las acciones requieren `-allow-write` al arrancar el servidor.
La CLI y MCP comparten validaciones, selección de VM y política de retención.
El servidor publica y valida un [esquema de entrada](docs/adr/0025-selectores-nulos-mcp.md) que rechaza
`null` en `secondary`, `machines` y `file_systems`. Omitir `secondary` selecciona el principal en cada petición.
Omitir `machines` o enviar `[]` mantiene la selección predeterminada de cada herramienta.
Al decodificar las peticiones, MCP distingue una opción omitida de un selector vacío, incluidos los elementos de
`disks` y `file_systems`. Así, por ejemplo,
`verify` rechaza `{"snapshot":""}` antes de abrir el repositorio. Los límites de paralelismo explícitos
deben ser positivos en la vista previa y en la copia.
La [política de recuperación de MCP](docs/adr/0014-operaciones-mcp.md) limita los destinos de las acciones.

### Recuperación (`internal/recovery`)

Restauración y navegación por archivos (ver `RECOVERY_DESIGN.md`).

## 4. Flujo de backup de una VM

Si se configura rotación, antes de procesar las VM se comprueban el montaje y la identidad del repositorio.
Todas las VM de la ejecución usan el mismo directorio abierto hasta que termina la última copia.

1. Esperar un turno general (`parallel`) y adquirir el bloqueo de la VM por UUID (`flock`). Si está ocupado,
   omitir esta VM. Comprobar el UUID al consultar la VM y antes de arrancarla en pausa si estaba apagada.
   Para ese arranque también se comprueba antes el acceso al repositorio.
2. Cerrar los trabajos interrumpidos de virtkeep y
   [reconciliar los checkpoints con los snapshots](BACKUP_DESIGN.md#6-reconciliación-tras-una-interrupción).
   Si no se puede consultar el repositorio, terminar sin modificar los checkpoints.
3. Decidir FULL o incremental. Si hay que leer un disco entero, obtener también un turno de `parallel_full`.
   Volver a comprobar la identidad de la VM, sus discos, los permisos de QEMU y el espacio para scratch.
4. Congelar los sistemas de ficheros si la política lo pide.
5. Llamar **una vez** a `DomainBackupBegin` con el XML del backup. Si algún disco admite incrementales, incluir en
   esa llamada el XML del checkpoint nuevo para que ambos queden en el mismo instante.
6. Descongelar inmediatamente, también si el paso 5 falla.
7. Copiar el XML, la NVRAM y el estado del TPM.
8. Conectar por NBD, consultar asignación y bitmap, y calcular las regiones que hay que leer.
9. Si se usa staging, reservar espacio, leer las regiones a disco local y cerrar el job. El contraste y el staging
   comparten el fichero temporal y contabilizan las reservas de las demás VM.
10. Montar el árbol y ejecutar `restic backup` desde fuera del montaje. Los incrementales indican el padre
    mediante `--parent` y los FULL usan `--force`.
11. Desmontar, cerrar el job de libvirt si sigue abierto y esperar a que termine.
12. Verificar el snapshot (`RESTIC_DESIGN.md`, apartado 5).
13. Tras verificar la copia, retirar el checkpoint anterior de la misma serie. En una rotación solo se
    fusionan los de ese repositorio y los retirados expresamente ([ADR 17](docs/adr/0017-rotacion.md)).
14. Apagar la VM si sigue en pausa por la copia y nunca se ha reanudado. Liberar el bloqueo y el turno general.

Si la captura falla tras crear el checkpoint, se pide a libvirt que fusione sus cambios con el padre. Si la
fusión falla, se conservan ambos hasta verificar un FULL. La continuidad se determina por la relación de
parentesco de los checkpoints, incluso cuando retrocede el reloj ([ADR 7](docs/adr/0007-fecha-de-captura.md)).

### Avisos

Cada VM puede tener su propio check de Healthchecks (`internal/healthchecks`). Recibe el inicio, el resultado y el final
del log de cada copia:

- Una copia omitida porque otra sigue en marcha no se notifica como fallo: el resultado lo dará la que está en curso.
- Si la copia termina bien pero no se puede notificar, la ejecución falla: el check dará una alarma falsa y hay que
  saber por qué. El aviso de inicio solo se intenta una vez y no detiene la copia.

Los canales de `notifiers` (`internal/notify`) reciben un mensaje cuando fallan las copias o el mantenimiento
con `consolidate`, `verify` o `replicate`. Con `status -notify` se avisa también de las VM sin copias recientes
y de los errores al consultar su antigüedad.

- Como no hay estado local, no se recuerda lo ya avisado: cada ejecución que encuentra un problema envía un mensaje.
- El correo exige cifrado, salvo si el servidor es el propio equipo.

Quien conoce la dirección de un check o un webhook o el token de un bot puede usarlos. Para evitar que aparezcan en
los errores y los logs, `internal/post` usa el código HTTP y descripciones locales. La respuesta del servidor y los
errores del transporte pueden repetir la URL privada.

## 5. Estado

No se guarda ninguno. Cada dato tiene un único origen:

| Dato | Origen |
| --- | --- |
| Checkpoint vigente | libvirt, por el prefijo `virtkeep-` y, en rotación, el ID del repositorio |
| Medio conectado | ID de `restic cat config` en el directorio abierto en el montaje autorizado |
| Snapshot que le corresponde | Repositorio, por la etiqueta `run=<uuid>` |
| Si un snapshot está completo | Resumen que Restic guarda en el propio snapshot (`RESTIC_DESIGN.md`, apartado 5) |
| Fecha de cada región | `restic ls` del snapshot padre |
| Última lectura completa y última congelación conseguida | Manifiesto del padre |
| Qué falta por replicar | Fecha y etiquetas `run` de las copias completas de cada VM en el secundario |
| Historial y errores | Logs del sistema |

Todas las líneas del log de una copia llevan el nombre de la VM (`domain`) y el UUID de ejecución (`run`), el mismo que
identifica al checkpoint y al snapshot. Si un incremental no es posible y se hace un FULL en su lugar, el FULL tiene otro
UUID, que figura en el log como `next_run`: el intento fallido puede haber dejado un snapshot con el primero.

## 6. Estructura del código

```text
cmd/virtkeep/          # único binario
internal/
  browse/              # sesión para ver los archivos de una copia
  capture/             # NBD y mapa de bloques
  catalog/             # copias que hay en el repositorio y su antigüedad
  config/
  healthchecks/
  hypervisor/          # go-libvirt
  integration/         # pruebas con libvirt, QEMU, FUSE y Restic reales
  job/                 # flujo, bloqueo y reconciliación
  manifest/            # descripción de un snapshot
  mount/               # montajes FUSE que hay que limpiar
  notify/              # avisos por correo, Slack, Telegram y webhook
  post/                # envío de mensajes por HTTP
  recovery/
  region/              # división de un disco en regiones
  regionfs/            # FUSE
  restic/
  retention/           # qué copias se conservan
  workdir/             # directorio de trabajo: creación, bloqueo y espacio libre
docs/
  adr/
  COMPATIBILITY.md
  PERFORMANCE.md
spikes/                # prototipo desechable, con su módulo
tools/                 # versiones, scripts de las comprobaciones y comparación de rendimiento
```

Módulo: `github.com/inode64/virtkeep`. No crear `pkg/` ni directorios vacíos para fases futuras.

## 7. Interfaces

Solo en las fronteras que las pruebas necesitan sustituir, y declaradas por quien las usa: `Hypervisor` y `Repository` en
`internal/job`, y otras `Repository`, con lo mínimo para cada caso, en `internal/catalog`, `internal/recovery` e
`internal/browse`. La de `internal/manifest` se llama `Source`.

## 8. Seguridad

- Sockets NBD, scratch y staging en directorios que solo puedan leer root y el usuario de QEMU: contienen datos del
  invitado sin cifrar.
- Repositorio remoto de solo añadir cuando sea posible: un hipervisor comprometido no debe poder borrar sus copias.
- Las imágenes de los invitados no son de confianza.
