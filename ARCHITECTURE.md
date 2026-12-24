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

virtkeep se ejecuta como root en el hipervisor: necesita los sockets de libvirt y QEMU, la NVRAM, el estado del TPM y
montar FUSE.

## 3. Componentes

### CLI

Único punto de entrada. Las copias continuas las lanza cron o un timer del sistema: cada ejecución hace un incremental
de las VM configuradas y termina. Si más adelante hay un modo servicio, será un subcomando del mismo binario.

| Comando | Función |
| --- | --- |
| `backup` | FULL o incremental, según corresponda |
| `consolidate` | Aplicar la retención y liberar espacio, solo sobre el repositorio |
| `list` | Ver las VM del hipervisor y qué discos se pueden copiar |
| `snapshots`, `status` | Listar puntos y comprobar la antigüedad de las copias |
| `mcp` | Responder a las consultas de un asistente de IA |
| `browse` | Navegar por los archivos de un punto |
| `restore` | Recuperar discos o la VM |
| `replicate` | Copiar a los repositorios secundarios lo que les falte |
| `verify`, `doctor` | Comprobar copias y entorno |

### Configuración (`internal/config`)

Un fichero YAML. Las opciones de la línea de órdenes ganan al fichero, y el fichero al entorno:

- Las claves desconocidas o repetidas son un error, igual que las rutas relativas: dependerían de quién lance virtkeep.
- El repositorio del fichero sustituye a cualquier variable de Restic. Una variable olvidada mandaría la copia a otro
  repositorio, donde falta el snapshot padre, y rompería la serie de incrementales.
- `RESTIC_HOST` se ignora: ocultaría las copias de los demás equipos, y un repositorio sin ellas parecería vacío.
- Con varias VM, el fallo de una no impide copiar las demás. El código de salida es distinto de cero si falta alguna.

### Hipervisor (`internal/hypervisor`)

Adaptador sobre `digitalocean/go-libvirt`, que habla el protocolo RPC de libvirt sin `libvirt.so`. Se encarga de:

- Descubrir dominios, discos y capacidades.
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
sin cambios devuelve **siempre** `EIO`, también a root.

### Almacén (`internal/restic`)

Ejecuta `restic` con argumentos separados, salida JSON, cancelación y códigos de salida interpretados.

### Catálogo (`internal/catalog`)

Deduce del repositorio qué copias hay y de cuándo es la última de cada VM. Las VM se reconocen por su UUID, que está en
la etiqueta `vm`; el nombre que tenían al copiarlas está en `name`. Si varios hipervisores comparten repositorio, una VM
configurada solo cuenta en `status` las copias hechas desde su propio hipervisor, porque otra puede llamarse igual.
Para asociar las VM de la configuración con su historial, la CLI consulta el UUID en libvirt o lo deduce de los
nombres guardados en el repositorio ([ADR 8](docs/adr/0008-identidad-de-vm.md)).

### Asistentes de IA (`virtkeep mcp`)

Servidor MCP por la entrada y salida estándar, con el SDK oficial. Ofrece `list_machines`, `list_snapshots` y
`get_status`, que son las mismas consultas que `list`, `snapshots` y `status`. No hay ninguna herramienta que copie,
restaure o borre: quien convenza al asistente no puede tocar las copias. No escucha en la red; para consultar otro equipo
se ejecuta por SSH.

### Recuperación (`internal/recovery`)

Restauración y navegación por archivos (ver `RECOVERY_DESIGN.md`).

## 4. Flujo de backup de una VM

1. Adquirir el bloqueo de la VM (`flock`). Si está ocupado, omitir esta VM.
2. Consultar los checkpoints en libvirt y los snapshots en el repositorio, y reconciliarlos (`BACKUP_DESIGN.md`,
   apartado 6). Si el repositorio no responde, terminar sin tocar la VM.
3. Decidir FULL o incremental y comprobar el espacio de scratch y staging.
4. Congelar los sistemas de ficheros si la política lo pide.
5. Llamar **una vez** a `DomainBackupBegin` con el XML del backup. Si algún disco admite incrementales, incluir en
   esa llamada el XML del checkpoint nuevo para que ambos queden en el mismo instante.
6. Descongelar inmediatamente, también si el paso 5 falla.
7. Copiar el XML, la NVRAM y el estado del TPM.
8. Conectar por NBD, consultar asignación y bitmap, y calcular las regiones que hay que leer.
9. Con staging: leer las regiones a disco local y cerrar el job. Sin staging: se leerán bajo demanda.
10. Montar el árbol y ejecutar `restic backup`, desde fuera del montaje, con el snapshot confirmado como padre.
11. Desmontar, cerrar el job de libvirt si sigue abierto y esperar a que termine.
12. Verificar el snapshot (`RESTIC_DESIGN.md`, apartado 5).
13. Si había un checkpoint anterior, borrarlo para confirmar la copia.
14. Liberar el bloqueo.

Si algo falla entre los pasos 5 y 12, se borra el checkpoint **nuevo**: libvirt fusiona sus cambios con el anterior y el
siguiente incremental los recoge.

### Avisos

Cada VM puede tener su propio check de Healthchecks (`internal/healthchecks`). Recibe el inicio, el resultado y el final
del log de cada copia:

- Una copia omitida porque otra sigue en marcha no se notifica como fallo: el resultado lo dará la que está en curso.
- Si la copia termina bien pero no se puede notificar, la ejecución falla: el check dará una alarma falsa y hay que
  saber por qué. El aviso de inicio solo se intenta una vez y no detiene la copia.

Los canales de `notifiers` (`internal/notify`) reciben un mensaje cuando fallan copias y, si se ejecuta
`status -notify`, cuando hay copias atrasadas:

- Como no hay estado local, no se recuerda lo ya avisado: cada ejecución que encuentra un problema envía un mensaje.
- El correo exige cifrado, salvo si el servidor es el propio equipo.

La dirección de un check o de un webhook y el token de un bot no aparecen en los logs ni en los errores: quien los conoce
puede usarlos.

## 5. Estado

No se guarda ninguno. Cada dato tiene un único origen:

| Dato | Origen |
| --- | --- |
| Checkpoint vigente | libvirt, por el prefijo `virtkeep-` |
| Snapshot que le corresponde | Repositorio, por la etiqueta `run=<uuid>` |
| Si un snapshot está completo | Resumen que Restic guarda en el propio snapshot (`RESTIC_DESIGN.md`, apartado 5) |
| Fecha de cada región | `restic ls` del snapshot padre |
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
