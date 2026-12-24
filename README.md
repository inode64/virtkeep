# virtkeep

Copias de seguridad continuas de máquinas virtuales QEMU/KVM gestionadas por libvirt, con [Restic](https://restic.net)
como almacén. Un solo binario en Go.

> **Estado:** el circuito completo funciona en laboratorio: FULL, incrementales y restauración de una VM con sus discos,
> su NVRAM y su TPM. Todavía no está listo para producción: ver [`ROADMAP.md`](ROADMAP.md).

## Qué hace

- **Copia de forma continua**: un FULL inicial y, desde entonces, solo los bloques modificados. No hace falta repetir el
  FULL periódicamente.
- **Consolida sin tocar la VM**: cada incremental produce un snapshot de Restic completo, así que las copias intermedias
  se pueden borrar en cualquier momento.
- **Ahorra espacio**: Restic deduplica y comprime entre copias, discos y VM.
- **Permite navegar por los archivos** de cualquier copia, sin restaurarla ni arrancar la VM.
- Guarda también la definición de la VM (XML), la NVRAM de UEFI y el estado del TPM emulado.
- Se ejecuta en el propio hipervisor y almacena en un repositorio local o remoto.
- Restaura discos o VM completas.

## Cómo funciona

1. libvirt inicia el backup y crea un checkpoint en el mismo instante.
2. virtkeep lee por NBD qué bloques han cambiado.
3. Presenta cada disco a Restic como un árbol de ficheros de tamaño fijo (*regiones*). Solo las regiones modificadas
   tienen contenido legible; las demás se reutilizan del snapshot anterior.
4. Si Restic termina bien y el resultado se verifica, el checkpoint nuevo sustituye al anterior.

virtkeep no tiene base de datos: todo lo que necesita saber está en libvirt y en el repositorio.

## Ejecución local, almacenamiento local o remoto

virtkeep se instala en cada hipervisor y habla con libvirt y QEMU por sockets Unix. No administra hipervisores a
distancia. El repositorio puede estar en un disco local o en cualquier destino remoto de Restic: REST server, S3, SFTP,
etc.

## Instalación

Hace falta Go; las [dependencias](#dependencias) en ejecución son aparte.

```sh
make build
sudo make install             # en /usr/local; con PREFIX=/usr, en /usr
restic init                   # con RESTIC_REPOSITORY y RESTIC_PASSWORD_FILE, si el repositorio no existe
sudo install -d -m 700 /etc/virtkeep
sudo install -m 600 examples/virtkeep.yaml /etc/virtkeep/virtkeep.yaml   # y adaptarlo
sudo virtkeep doctor
```

La instalación no activa nada. Con systemd, estos timers copian las VM cada día, y cada semana comprueban el
repositorio y borran las copias que la retención no conserva:

```sh
sudo systemctl enable --now virtkeep-backup.timer virtkeep-maintenance.timer
sudo systemctl edit virtkeep-backup.timer   # otro horario: OnCalendar= vacío y debajo OnCalendar=hourly
```

Sin systemd, [`examples/virtkeep.cron`](examples/virtkeep.cron) hace lo mismo. Si el repositorio no deja borrar desde el
hipervisor, el mantenimiento se programa en otra máquina. Para Gentoo hay un ebuild en
[`packaging/gentoo`](packaging/gentoo), que se copia a `app-backup/virtkeep` de un overlay.

## Configuración

virtkeep lee `/etc/virtkeep/virtkeep.yaml`, u otro fichero con `-config`. [`examples/virtkeep.yaml`](examples/virtkeep.yaml)
explica todas las claves. Solo hacen falta el repositorio, su contraseña y las VM:

```yaml
restic:
  repository: rest:https://backup.example.org/web01/
  password_file: /etc/virtkeep/password
machines:
  - name: web
  - name: database
    exclude: [vdb]
```

```sh
virtkeep doctor         # comprueba la configuración, el repositorio y cada VM
virtkeep backup         # copia todas las VM de la lista
virtkeep backup web     # copia solo esa
virtkeep list           # VM del hipervisor y qué discos se pueden copiar
virtkeep snapshots web  # copias que hay en el repositorio
virtkeep status         # última copia de cada VM; falla si alguna es más antigua que max_age
virtkeep consolidate    # borra las copias que la retención no conserva; admite -dry-run
virtkeep replicate      # copia a los repositorios secundarios lo que les falte
virtkeep verify         # comprueba el repositorio y la última copia de cada VM; con -restore, la restaura y la borra

virtkeep browse web /mnt/web                 # archivos de la última copia, hasta Ctrl+C
virtkeep browse -at 2026-01-31 web /mnt/web  # los de la última copia de ese día

virtkeep restore 1a2b3c4d /srv/web                 # escribe la VM en un directorio nuevo; con -define, la da de alta
virtkeep restore -disk vda 1a2b3c4d /srv/vda.raw   # solo un disco
virtkeep restore -disk vda -disk vdb 1a2b3c4d /srv/discos   # varios, en un directorio nuevo
```

`restore` recibe el identificador de una copia, que muestra `snapshots`, y nunca sobrescribe nada.

`list`, `snapshots` y `status` admiten `-json`. Todos menos `doctor`, `backup`, `list` y `restore -define` funcionan
sin libvirt, desde cualquier máquina con acceso al repositorio. Las VM de la configuración son las del propio hipervisor:
en otra máquina se usa un fichero sin `machines`, y `consolidate`, `replicate`, `verify` y `status` se aplican a todas
las del repositorio.

### Avisos

- `healthchecks`, en cada VM: la dirección de un check que recibe el resultado de cada copia. `consolidate`,
  `verify` y `replicate` tienen el suyo.
- `notifiers`: correo, Slack, Telegram o un webhook. Reciben las copias que fallan. `virtkeep status -notify` avisa
  además de las atrasadas; se puede lanzar una vez al día.

`virtkeep doctor -notify` envía un mensaje de prueba por todos los canales.

### Asistentes de IA

`virtkeep mcp` permite que un asistente consulte por MCP las VM, los backups y su antigüedad. Solo lee. Por ejemplo, en
Claude Code:

```sh
claude mcp add virtkeep -- ssh root@hipervisor virtkeep mcp
```

### Repositorio

El repositorio tiene que existir (`restic init`). El fichero puede contener credenciales y elige órdenes que se ejecutan
como root, así que virtkeep lo rechaza si otros usuarios pueden leerlo o su grupo escribirlo.

### Límites

- Solo los discos qcow2 (`compat=1.1`) tienen incrementales. Los raw, LVM y qcow2 antiguos se leen enteros en cada copia,
  aunque solo se guarda lo nuevo. `virtkeep list` dice cuáles son.
- La copia de una VM falla si tiene un disco `lun`, `vhostuser` o `shareable`, salvo que se excluya: otro programa puede
  escribir en él durante la copia.
- No se copia lo que la VM guarda fuera de sus discos, como un dispositivo SCSI o un directorio del anfitrión. Cada copia
  lo dice en el log y en su manifiesto.
- La NVRAM de UEFI y el TPM se leen justo después del instante de los discos. Si el firmware está escribiendo su NVRAM,
  durante el arranque, la copia puede mezclar dos estados.

## Dependencias

| En ejecución | Uso |
| --- | --- |
| libvirt y QEMU | Ya presentes en el hipervisor |
| `restic` | Almacenamiento; se invoca como proceso externo |
| `fusermount3` | Montar el árbol que lee Restic; suele estar en el paquete `fuse3` |
| `qemu-img` | Restaurar en qcow2; viene con QEMU |
| `fusermount` (opcional) | Navegar por una copia: es el que usa `restic mount`, y suele estar en el paquete `fuse` |
| `guestmount` (opcional) | Navegar por los archivos de una copia de forma aislada |

El binario se compila con `CGO_ENABLED=0`. No necesita Python, `libvirt.so` ni `libnbd.so`.

| Librería Go | Uso |
| --- | --- |
| [`digitalocean/go-libvirt`](https://github.com/digitalocean/go-libvirt) | API de libvirt, sin CGO |
| [`digitalocean/go-nbd`](https://github.com/digitalocean/go-nbd) | Cliente NBD con dirty bitmaps, sin CGO |
| [`hanwen/go-fuse`](https://github.com/hanwen/go-fuse) | Árbol de regiones que lee Restic |
| [`yaml/go-yaml`](https://github.com/yaml/go-yaml) | Fichero de configuración |
| [`wneessen/go-mail`](https://github.com/wneessen/go-mail) | Avisos por correo |
| [`beevik/etree`](https://github.com/beevik/etree) | Definición de la VM restaurada |
| [`modelcontextprotocol/go-sdk`](https://github.com/modelcontextprotocol/go-sdk) | Consultas por MCP |

## Por qué no virtnbdbackup

[virtnbdbackup](https://github.com/abbbi/virtnbdbackup) usa la misma API de libvirt y es un proyecto maduro. virtkeep
existe porque busca otra cosa:

- **Un solo binario**, sin intérprete de Python ni sus módulos en el hipervisor.
- **Restic como almacén**: cifrado, deduplicación entre VM, destinos remotos y retención sin formato propio.
- **Sin volver a hacer un FULL**: cada copia incremental es completa, y se pueden borrar las antiguas sin reescribir
  nada.

No es más rápido. En un repositorio local tarda más y gasta más CPU, casi toda de Restic:
[`docs/PERFORMANCE.md`](docs/PERFORMANCE.md) tiene las medidas y cómo repetirlas.

## Documentación

- [`SPEC.md`](SPEC.md): requisitos y criterios de aceptación.
- [`ARCHITECTURE.md`](ARCHITECTURE.md): componentes, flujo y estructura del código.
- [`BACKUP_DESIGN.md`](BACKUP_DESIGN.md): copias continuas, checkpoints y fallos.
- [`RESTIC_DESIGN.md`](RESTIC_DESIGN.md): modelo de regiones, repositorios y consolidación.
- [`RECOVERY_DESIGN.md`](RECOVERY_DESIGN.md): restauración y navegación por archivos.
- [`docs/PERFORMANCE.md`](docs/PERFORMANCE.md): comparación con virtnbdbackup y sus consecuencias.
- [`ROADMAP.md`](ROADMAP.md): fases y criterios de salida.

## Desarrollo

```sh
make tools   # instala en bin/ las versiones fijadas en tools/versions.mk
make check   # análisis estático, seguridad, documentos, compilación y pruebas
make fmt     # corrige el formato; «go fix -tags=integration ./...» aplica lo que propone fix-check

make tools-integration   # instala rest-server en bin/
make test-integration    # copias reales con un libvirt propio; unos dos minutos y 3 GB de memoria
make test-system         # las mismas como root, con QEMU en otro usuario; AS_ROOT=... si no se usa sudo
```

Con `VIRTKEEP_GUEST_IMAGE=<imagen qcow2>` se añade una prueba con un sistema operativo real. Sirve una imagen
«cloudinit» de Alpine Linux; necesita también `mkisofs`.

`make tools` necesita Go, Python 3 y npm. Las mismas comprobaciones se ejecutan en GitHub Actions, junto con CodeQL
cuando el repositorio es público. Las pruebas de integración no se ejecutan allí: necesitan KVM, QEMU, libvirt, FUSE y
Restic. `make test-system` no toca el libvirt del equipo: usa uno propio, con ficheros y dispositivos privados. Las
versiones probadas están en [`docs/COMPATIBILITY.md`](docs/COMPATIBILITY.md).

## Licencia

[Apache License 2.0](LICENSE).
