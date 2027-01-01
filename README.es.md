# virtkeep

**Copia solo lo que ha cambiado en una máquina virtual y recupera un archivo sin restaurar el disco entero.**

[English](README.md) | [Español](README.es.md)

virtkeep hace copias de seguridad de las máquinas QEMU/KVM en marcha de un equipo con libvirt. Tras la primera copia
completa, solo lee las regiones modificadas de los [discos qcow2 compatibles](#límites). Cada snapshot de
[Restic](https://restic.net) es completo. Puedes restaurar cualquiera o abrirlo como un directorio y sacar un archivo.
virtkeep es un único binario que ejecuta Restic. No necesitas instalar un servidor ni una base de datos.

**Cuatro VM en marcha y 660 GiB de discos virtuales.** La primera copia tardó 50 min 47 s. La siguiente tardó
40 s tras acumular entre 16 y 52 minutos de cambios por VM. Consulta los [casos de uso](#casos-de-uso) y las
[medidas de rendimiento](#rendimiento).

![Una sesión de terminal: la primera copia de la máquina web lee 334 ficheros en 11 segundos, la segunda lee 6 en 2,7
segundos, y un archivo borrado en la máquina se recupera de la copia, montada como un directorio](assets/demo.svg)

En esta sesión, en Debian 13, `web` tiene 1,1 GB de datos. Su primera copia lo lee todo. Después se añade una línea a un
archivo, y la segunda copia solo lee 6 de los 334 ficheros, de 4 MiB como mucho, en los que virtkeep divide la máquina.
Cuando ese archivo se borra por error, la última copia se monta como un directorio y lo devuelve, con `web` en marcha.
Los tiempos se midieron con el repositorio en el mismo disco y `web` emulada sin KVM, dentro de una máquina virtual con
dos procesadores. La sesión oculta el log, que sale por la salida de errores.

## Inicio rápido

En el hipervisor con Debian 13, [instala virtkeep](#instalación) y sus [dependencias](#dependencias).
Para crear un repositorio local, sustituye `web` por el nombre de una máquina en marcha que aparezca en `virsh list`.

```sh
sudo install -d -m 700 /etc/virtkeep
sudo sh -c 'umask 077; set -C; openssl rand -base64 32 > /etc/virtkeep/password'
sudo sh -c 'umask 077; set -C; cat > /etc/virtkeep/virtkeep.yaml' <<'END'
restic:
  repository: /srv/virtkeep
  password_file: /etc/virtkeep/password
libvirt:
  socket: /run/libvirt/libvirt-sock
machines:
  - name: web
END
sudo restic init --repo /srv/virtkeep --password-file /etc/virtkeep/password
sudo virtkeep doctor
sudo virtkeep backup
```

Guarda una copia de `/etc/virtkeep/password` en otro sitio: sin ella nadie puede leer las copias. Vuelve a ejecutar
`sudo virtkeep backup` y solo leerá lo que haya cambiado, si el disco es una imagen qcow2: los demás
[se leen enteros cada vez](#límites). Para sacar un archivo de la última copia:

```sh
sudo apt install guestmount
sudo mkdir -p /mnt/web
sudo virtkeep mount web /mnt/web
sudo cp /mnt/web/etc/hostname /tmp/
sudo virtkeep unmount /mnt/web
```

`guestmount` trae un centenar de paquetes. Sin él, `mount -raw` muestra los discos como imágenes.

`sudo systemctl enable --now virtkeep-backup.timer` hace una copia cada día. Un repositorio en el mismo equipo se pierde
con él. Consulta [Configuración](#configuración) para enviar las copias a otro y elegir cuánto se conservan.

El [registro de cambios](CHANGELOG.md) cuenta qué cambia en cada versión, y [SECURITY.md](SECURITY.md), en inglés, qué
protege las copias y cómo comunicar una vulnerabilidad en privado.

## Casos de uso

- **Copiar varias VM por la noche.** Con `web` y `database` configuradas, ejecuta `virtkeep backup -dry-run` para ver
  qué VM necesitan una copia completa y por qué. Ejecuta `virtkeep backup` y revisa con `virtkeep status` si hay
  copias atrasadas.
- **Recuperar un archivo borrado hoy.** Con `guestmount` instalado y un directorio vacío en `/mnt/web`, ejecuta
  `virtkeep browse -at yesterday web /mnt/web`. Copia el archivo desde otra terminal y pulsa Ctrl+C en la primera.
- **Guardar una segunda copia en otra ubicación.** Haz la copia local. Inicializa y configura un repositorio
  secundario llamado `offsite`. Ejecuta `virtkeep replicate -secondary offsite` y `virtkeep verify -secondary offsite`.
  Si se corta la conexión, puedes repetir el envío sin volver a copiar la VM.
- **Ensayar una recuperación.** Si caben los discos en `backup.directory`, ejecuta `virtkeep verify -restore web`.
  Restaura la última copia completa en un directorio temporal y borra los ficheros de prueba sin arrancar la copia.
  Usa `virtkeep inspect ID` con el ID del snapshot para ver qué debes recuperar aparte, como un kernel externo.

## Rendimiento

Las dos ejecuciones usaron las mismas cuatro VM, once discos qcow2 y un repositorio local. La incremental
leyó un **99,2 % menos de datos** y tardó un **98,7 % menos**. Cada VM quedó con dos puntos de recuperación
que se pueden restaurar por separado.

| Copia | Duración | Datos leídos | Añadido al repositorio |
| --- | ---: | ---: | ---: |
| Primera completa | 50 min 47 s | 652,59 GiB | 246,72 GiB |
| Siguiente incremental | 40 s | 5,12 GiB | 446,28 MiB |

La incremental recogió 1,34 GiB de cambios. Con escrituras dispersas, modificar un solo bloque puede obligar a
leer una región entera de 4 MiB. Para estimar la duración de la copia nocturna, mide un día de cambios en tus VM.

En otra prueba sobre NFS, aumentar de 16 a 64 MiB el tamaño objetivo de los paquetes de Restic elevó la velocidad
media de escritura de 124,5 a 145 MB/s (**16,5 %**).
Consulta los [ajustes de NFS](docs/PERFORMANCE.md#ajuste-de-escritura-en-nfs).

## Qué hace

- **Copia de forma continua** sin programar copias completas periódicas en los discos que registran los cambios.
- **Consolida sin tocar la VM**: cada incremental produce un snapshot de Restic completo, así que las copias intermedias
  se pueden borrar en cualquier momento.
- **Ahorra espacio**: Restic deduplica y comprime entre copias, discos y VM.
- **Permite navegar por los archivos** de cualquier copia, sin restaurarla ni arrancar la VM.
- Guarda también la definición de la VM (XML), la NVRAM de UEFI y el estado del TPM emulado.
- Se ejecuta en el propio hipervisor y almacena en un repositorio local o remoto.
- Restaura discos o VM completas.

## Cómo funciona

1. libvirt inicia el backup y, si algún disco admite incrementales, crea su checkpoint en el mismo instante.
2. virtkeep lee por NBD qué bloques han cambiado.
3. Presenta cada disco a Restic como un árbol de ficheros de tamaño fijo (*regiones*). Solo las regiones modificadas
   tienen contenido legible; las demás se reutilizan del snapshot anterior.
4. Si Restic termina bien y el resultado se verifica, el checkpoint nuevo sustituye al anterior de esa serie.
   Los [USB rotatorios](#discos-usb-rotatorios) tienen una serie independiente por repositorio.

virtkeep no tiene base de datos: todo lo que necesita saber está en libvirt y en el repositorio.

## Ejecución local, almacenamiento local o remoto

virtkeep se instala en cada hipervisor y habla con libvirt y QEMU por sockets Unix. No administra hipervisores a
distancia. El repositorio puede estar en un disco local o en cualquier destino remoto de Restic: REST server, S3, SFTP,
etc.

## Instalación

Para instalar [virtkeep 1.0.0](CHANGELOG.md) puedes [compilar desde el código fuente](#compilar-desde-el-código-fuente)
o usar los paquetes para Linux x86-64 de las [versiones publicadas](https://github.com/inode64/virtkeep/releases).
Descarga `SHA256SUMS` de la misma versión que el paquete y ejecuta `sha256sum --check --ignore-missing SHA256SUMS`
en el directorio de descarga. Comprueba que el resultado incluya tu archivo y que la suma coincida antes de instalarlo.

- En Debian 13, ejecuta `sudo apt install ./virtkeep_amd64.deb`.
- En otras distribuciones, extrae `virtkeep-linux-amd64.tar.gz` e instala el binario `virtkeep` en `/usr/local/bin`.
  El archivo también incluye las unidades de systemd, la regla de AppArmor y ejemplos de configuración.
- En Gentoo, instálalo desde el [overlay inode64](#gentoo).

Comprueba el binario instalado con `virtkeep version`. Los paquetes de la versión 1.0.0 muestran `virtkeep v1.0.0`.

Hace falta Restic 0.17.1 o posterior, libvirt 7.6.0 o posterior y QEMU 6.1 o posterior. Debian 12 y Ubuntu 24.04 tienen
un Restic más antiguo, y el paquete no se instala en ellos.

Si AppArmor confina las VM, como en Debian y Ubuntu, QEMU necesita permiso para crear su socket en el directorio de
trabajo. El paquete de Debian instala la [regla](packaging/apparmor/virtkeep). Si cambias `backup.directory`, cámbialo
también en la regla. En las VM activas con perfil dinámico de AppArmor, `doctor` comprueba en los ficheros del perfil
si QEMU puede escribir el socket. Sin ese permiso la copia falla con `Failed to bind socket` y la VM sigue funcionando.

Para instalar la regla a mano, ejecuta esta orden desde el árbol de fuentes. Si has descomprimido el archivo de la
versión publicada, usa `apparmor/virtkeep` como fichero de origen.

```sh
sudo install -D -m 644 packaging/apparmor/virtkeep /etc/apparmor.d/abstractions/libvirt-qemu.d/virtkeep
```

### Gentoo

El [overlay inode64](https://github.com/inode64/inode64-overlay), que está en la lista oficial de repositorios, tiene
un ebuild live que compila la rama `main`. Como root:

```sh
emerge --ask --noreplace app-eselect/eselect-repository dev-vcs/git
eselect repository enable inode64-overlay
emaint sync -r inode64-overlay
echo 'app-backup/virtkeep **' >> /etc/portage/package.accept_keywords/virtkeep
emerge --ask app-backup/virtkeep
```

Instala los timers de systemd, que no activa, y los ejemplos de configuración en
`/usr/share/doc/virtkeep-*/examples`. En un equipo con AppArmor, pon `USE=apparmor` para instalar la regla de QEMU.
El hipervisor necesita además `app-emulation/libvirt` con `USE=qemu`.

Para actualizarlo, ejecuta `emerge --ask --oneshot app-backup/virtkeep`.

### Compilar desde el código fuente

Instala la versión de Go que indica [`go.mod`](go.mod) y las [dependencias en ejecución](#dependencias).
Ejecuta estas órdenes en el directorio del código fuente.

```sh
make build
sudo make install             # en /usr/local; con PREFIX=/usr, en /usr
```

En un clon del repositorio, Go lee la versión de Git. Si compilas desde el archivo de fuentes de la versión 1.0.0,
usa `make build VERSION=v1.0.0` para que el binario muestre la misma versión que los paquetes.

Para un repositorio local nuevo, sigue el [inicio rápido](#inicio-rápido). Si usas el ejemplo de configuración
completo, prepara el fichero de contraseña de Restic y define `RESTIC_REPOSITORY` y `RESTIC_PASSWORD_FILE`
antes de inicializar el repositorio.

```sh
restic init                   # solo para un repositorio nuevo
sudo install -d -m 700 /etc/virtkeep
sudo install -m 600 examples/virtkeep.yaml /etc/virtkeep/virtkeep.yaml   # solo la primera vez
sudoedit /etc/virtkeep/virtkeep.yaml
sudo virtkeep doctor
```

En el código fuente y en el archivo de la versión, `virtkeep.yaml` y `virtkeep.cron` están en `examples/`.
Tras `make install`, búscalos por defecto en `/usr/local/share/doc/virtkeep/`. El paquete Debian y
`make install PREFIX=/usr` los instalan en `/usr/share/doc/virtkeep/`.

En el YAML indica el mismo [repositorio](#repositorio) y fichero de contraseña, las VM y la retención.
Quita las secciones de ejemplo que no vayas a usar, incluida la clave de cada una. Por ejemplo, si no tienes
réplicas, elimina toda la sección `secondaries`. `doctor` intenta abrir cada secundario y comprueba los permisos
de escritura, el montaje local y la reserva de espacio del directorio de trabajo y del scratch de cada VM.
Si faltan directorios, revisa el primero que ya existe sin crear los demás. Comprueba los permisos y montajes
del proceso que lo ejecuta. QEMU puede usar otro usuario y otro espacio de montajes.

La instalación no activa nada. Con systemd, estos timers copian las VM cada día y comprueban el repositorio cada
semana. Solo si `verify` termina bien se ejecuta `consolidate`. La replicación se programa aparte.

```sh
sudo systemctl daemon-reload
sudo systemctl enable --now virtkeep-backup.timer virtkeep-maintenance.timer
sudo systemctl edit virtkeep-backup.timer   # otro horario: OnCalendar= vacío y debajo OnCalendar=hourly
```

Sin systemd, instala [`examples/virtkeep.cron`](examples/virtkeep.cron) en `/etc/cron.d/virtkeep` si tu cron admite
ese directorio. Programa la copia diaria a la 01:00 y el mantenimiento los domingos a las 06:00.
Los timers de systemd añaden un retraso aleatorio de hasta diez minutos y recuperan ejecuciones pendientes.
Si el repositorio no deja borrar desde el hipervisor, programa el mantenimiento en otra máquina.

Con el paquete `bash-completion`, el tabulador completa los comandos, sus opciones y los nombres de las VM y de los
repositorios secundarios. Esos nombres solo los obtiene quien puede leer la configuración. Sin ese paquete, o con un
binario instalado a mano, añade `source <(virtkeep completion bash)` a `~/.bashrc`.

## Configuración

Como root, virtkeep lee `/etc/virtkeep/virtkeep.yaml`. Sin privilegios busca `virtkeep/virtkeep.yaml` en
`$XDG_CONFIG_HOME` o, por defecto, en `$HOME/.config`. Si faltan las dos variables, usa la carpeta personal que consta
en el sistema. Para elegir otro fichero usa `-config` antes de los nombres de las VM. Para usar el fichero
predeterminado, omite la opción. Tanto `-config` como `-secondary` rechazan un valor vacío.

Usa rutas absolutas para `libvirt.socket`, `libvirt.tpm_directory` y `backup.directory`, también cuando sustituyas
sus valores con `-socket`, `-tpm-directory` y `-directory`.

[`examples/virtkeep.yaml`](examples/virtkeep.yaml) explica todas las claves. Para copiar basta con el repositorio, su
contraseña y las VM.

```yaml
restic:
  repository: rest:https://backup.example.org/web01/
  password_file: /etc/virtkeep/password
machines:
  - name: web
    include: [vda]
  - name: database
    exclude: [vdb]
```

Usa los nombres de la columna `DISK` de `virtkeep list`. En el ejemplo, de `web` solo se copia `vda` y de `database`
se copian todos los discos salvo `vdb`. Si conectas otro disco, entrará en la copia de `database` y quedará fuera
de la de `web`. Sin listas se copian todos los discos de escritura, y la copia falla si alguno
[no es compatible](#límites).

Escribe un nombre por elemento, por ejemplo `include: [vda, vdb]`. Si combinas las dos listas, `exclude` tiene
prioridad. Un disco excluido puede estar ausente. `include` debe tener al menos un nombre. La copia falla si
falta un disco requerido tras aplicar ambas listas, si no se puede copiar o si no queda ninguno.
Comprueba la selección con `virtkeep doctor`.
Cambiar los discos que se copian obliga a hacer un FULL. Al restaurar la VM solo se conectan los discos copiados.

### Tamaño de región y copia temporal

`region_size` y `staging` se pueden elegir en `backup` o para cada VM en `machines`. La VM hereda lo que no
define. Las opciones `-region-size` y `-staging` prevalecen para todas las VM de esa ejecución.

- `region_size` admite de 64 KiB a 32 MiB (por defecto 4 MiB). Una región más pequeña permite leer menos ante
  escrituras dispersas, pero genera más ficheros. Cambiar el tamaño de una VM obliga a un FULL de esa VM.
- `staging: auto` copia los cambios a un fichero temporal en `backup.directory` para liberar antes a QEMU
  cuando el destino es remoto y caben en el espacio libre y en `backup.staging_limit` (16 GiB por defecto).
  En los demás casos lee directamente. `never` lee directamente y `always` exige espacio para la copia
  temporal aunque supere el límite de `auto`. Todos los modos respetan la reserva de scratch.

Cambiar solo el staging permite seguir con incrementales. El fichero temporal desaparece al cerrar la copia.
Para una copia local que sobreviva a un corte de red, usa un repositorio local y `virtkeep replicate`.
Asigna un valor a cada política o límite declarado en `backup` y `machines`; una clave seguida solo de comentarios se
rechaza, así que omítela para conservar el valor predeterminado o heredado.

`virtkeep backup -dry-run` indica el tamaño de región y la política de staging de cada VM. Durante la copia,
el registro indica si se usó el temporal (`staged`), los bytes que se escribieron en él (`temporary_bytes`) y
el tiempo desde el inicio de la lectura hasta el cierre de la captura (`since_read_start`). La congelación
del invitado se mide por separado.

Para ejecutar programas locales antes y después de cada intento de copia (por ejemplo, para coordinar el quiesce de una
aplicación), configura `hooks.pre` y `hooks.post` en `backup` o por VM con `command: [/ruta/absoluta, ...]` y un
`timeout` opcional (5m por defecto). Se invocan directamente sin shell, reciben metadatos `VIRTKEEP_*` sin las
variables `RESTIC_*` y `post` se ejecuta siempre tras un `pre` correcto aunque la copia falle. `doctor` comprueba los
ejecutables sin lanzarlos.

Sin nombres, `virtkeep backup` sigue el orden de `machines`. Los nombres explícitos sustituyen esa lista
para una ejecución. Por ejemplo, `virtkeep backup -dry-run database web database` muestra la previsión
de `database` y después la de `web`, una vez por VM. Cada una conserva sus opciones. Una VM ajena a la
lista usa las opciones generales e incluye todos los discos con permiso de escritura.

Las VM reciben su primer turno (`parallel`) en ese orden.
Ahí empieza a contar `elapsed`. Si hay que leer un disco entero, la VM puede tener que esperar otro turno
(`parallel_full`). Con varias copias en paralelo, esas lecturas pueden empezar en otro orden.
La espera cuenta para `elapsed` y queda fuera de `timeout`.

Una copia que dura minutos indica cada minuto cuántos ficheros ha leído y estima cuánto falta. Al final, el
registro compara lo que cambió en la VM (`changed_bytes`) con lo que hubo que leer (`read_bytes`) y lo que se
añadió al repositorio (`stored_bytes`). Si se lee mucho más de lo que cambió, puede ayudar una `region_size` menor.

```yaml
backup:
  region_size: 4MiB
  staging: auto
machines:
  - name: web
  - name: database
    region_size: 2MiB
    staging: never
```

### Discos USB rotatorios

Para copiar directamente al único USB conectado, monta cada disco por turno en el mismo directorio.
Cada uno tendrá su propio repositorio Restic. La primera copia de la VM en A será un FULL, igual que la
primera en B. Al volver A, virtkeep leerá los cambios desde la última copia de A, incluidos los que
se hicieron mientras estaba B. Cada disco permite restaurar por separado los instantes que se guardaron
en él. El tiempo sin conectar un disco puede aumentar la cantidad de cambios que hay que leer al volver.

1. Comprueba el montaje antes de inicializar cada repositorio. Usa `restic init` solo para uno nuevo.
   No clones un repositorio para preparar el siguiente disco. Cada uno necesita su propio ID.
2. En cada disco, con las credenciales de Restic configuradas, ejecuta la siguiente orden y anota solo
   el valor de `id`. Conserva también las credenciales de restauración fuera del hipervisor.

   ```sh
   restic -r /mnt/usb/virtkeep --password-file /etc/virtkeep/password --no-lock cat config
   ```

3. Sustituye los dos valores de ejemplo por esos ID completos de 64 caracteres hexadecimales en minúsculas.
   Este ejemplo usa el mismo fichero de contraseña para los dos repositorios.

   ```yaml
   restic:
     repository: /mnt/usb/virtkeep
     password_file: /etc/virtkeep/password
     rotation:
       mount: /mnt/usb
       ids:
         - ID_COMPLETO_DE_A
         - ID_COMPLETO_DE_B
   backup:
     staging: never
   machines:
     - name: web
   retention: {daily: 14, weekly: 4}
   ```

4. Ejecuta `virtkeep doctor` y `virtkeep backup -dry-run` para comprobar el ID y la previsión.
   Programa `virtkeep backup` como de costumbre. Comprueba cada medio con `virtkeep verify` y prueba
   periódicamente una restauración con `virtkeep verify -restore` donde haya espacio para ella.
   `virtkeep consolidate -dry-run` muestra la retención del medio conectado. Desmonta el USB una vez
   terminadas las operaciones antes de retirarlo.

El montaje debe existir y contener el repositorio, sin enlaces simbólicos ni montajes intermedios
entre ambos. La rotación utiliza `openat2`, el atributo de raíz de montaje de `statx` y `/proc/self/fd`.
Si no se puede comprobar el montaje o el ID, la copia falla antes de tocar la VM. El ejemplo usa
`staging: never` para leer directamente, sin guardar los cambios ni otro repositorio en el hipervisor.
Reserva [espacio temporal para QEMU](BACKUP_DESIGN.md#4-scratch-y-staging) en `backup.directory`.
Crece con lo que escribe la VM mientras dura la captura. Un USB lento puede aumentar ese consumo.
Cada USB debe tener capacidad para una copia completa y los cambios que conserve su retención.
Tras una caída de QEMU puede hacer falta otro FULL en cada disco cuando vuelva a conectarse.
Restic reutiliza los datos que ya están en ese repositorio.

Al retirar un USB de forma permanente, quita su ID de `ids`. Para liberar además sus checkpoints, añade
ese ID a `retire` dentro de `rotation`, por ejemplo `retire: [ID_COMPLETO_DE_B]`. Revisa `backup -dry-run`.
Tras verificar una nueva copia de cada VM en un medio autorizado, virtkeep intenta fusionar los checkpoints
retirados. Revisa el registro antes de quitar `retire`. Las copias existentes en B se conservan.
Si vuelves a autorizar B después de retirar sus checkpoints, su próxima copia será un FULL.

**Compatibilidad.** Actualiza todos los procesos que copian esas VM antes de activar la rotación.
Una versión anterior puede retirar checkpoints de los demás discos. Los discos virtuales raw y LVM
siguen requiriendo lectura completa. Si hay espacio para un principal permanente y quieres replicar
también los puntos intermedios, usa [secundarios](RESTIC_DESIGN.md#8-replicación).

### Órdenes

Sustituye `1a2b3c4d` y `5e6f7890` por identificadores de copias completas que muestre `snapshots`.
Los ejemplos con `5e6f7890` requieren una copia que contenga tanto `vda` como `vdb`.

```sh
virtkeep doctor         # comprueba la configuración, el repositorio y cada VM
virtkeep backup -dry-run  # anticipa FULL o incremental y explica el motivo para cada VM
virtkeep backup         # copia todas las VM de la lista
virtkeep backup web     # copia solo esa
virtkeep list           # VM del hipervisor y qué discos se pueden copiar
virtkeep repositories   # nombres de los secundarios y protección de copias pendientes
virtkeep snapshots web  # copias que hay en el repositorio
virtkeep snapshots -from 2026-01-01 -to 2026-01-31 web
virtkeep snapshots -from 1w -latest  # punto más reciente de cada VM en la última semana
virtkeep inspect 1a2b3c4d  # consistencia obtenida, discos y omisiones de una copia
virtkeep status         # comprueba la antigüedad de la última copia completa de cada VM
virtkeep status -json -max-age 26h  # fija el límite general para esta consulta
virtkeep consolidate    # borra las copias que la retención no conserva; admite -dry-run
virtkeep prune          # libera espacio sin usar en el repositorio (admite -secondary)
virtkeep replicate      # copia a los repositorios secundarios lo que les falte
virtkeep replicate -secondary usb  # copia solo a ese repositorio secundario
virtkeep replicate -parallel 2     # copia a varios repositorios secundarios a la vez
virtkeep verify         # comprueba la estructura del repositorio e inspecciona la última copia completa de cada VM
virtkeep verify -all-secondaries -parallel 2  # verifica todos los secundarios en paralelo
virtkeep verify -read 5%  # lee además una muestra de los datos del repositorio
virtkeep verify -snapshot 1a2b3c4d -restore  # prueba una restauración y borra los ficheros temporales
virtkeep verify -all    # comprueba todas las copias completas de las VM seleccionadas

mkdir -p /mnt/web                            # directorio libre para el montaje
virtkeep browse web /mnt/web                 # archivos de la última copia, hasta Ctrl+C o 8 horas (-limit)
virtkeep browse -at 2026-01-31 web /mnt/web  # última copia hasta el final de ese día, en hora local
virtkeep browse -raw 1a2b3c4d /mnt/web       # imágenes de solo lectura, por ejemplo /mnt/web/vda.raw

# Para recuperar archivos desde la misma terminal
virtkeep mount -limit 1h web /mnt/web       # devuelve el control cuando los archivos ya se pueden leer
virtkeep mounts -json                       # sesiones activas de browse y mount
virtkeep unmount /mnt/web                   # espera al cierre de la sesión y del repositorio

virtkeep restore -latest web /srv/ultima           # última copia completa de esta VM
virtkeep restore -at "2026-01-31 18:30" web /srv/anterior
virtkeep restore -at yesterday -disk vda web /srv/ayer.raw
virtkeep restore 1a2b3c4d /srv/web                 # escribe la VM en un directorio nuevo; con -define, la da de alta
virtkeep restore -dry-run 1a2b3c4d /srv/web        # estima el espacio necesario y el libre en el destino
virtkeep restore -meta-only 1a2b3c4d /srv/web-meta # solo XML, manifiesto, NVRAM y TPM, sin discos
virtkeep restore -disk vda 1a2b3c4d /srv/vda.raw   # solo un disco
virtkeep restore -disk vda -format qcow2 1a2b3c4d /srv/vda.qcow2
```

Por defecto, `restore` escribe imágenes qcow2 al recuperar una VM entera y raw al seleccionar discos con `-disk`.
La extensión del fichero no influye. Para cambiar el formato, usa `-format raw` o `-format qcow2`.
Dejar `-format`, `-disk` o `-mount` vacíos es un error.

Para un disco, indica un fichero nuevo. Para varios, repite `-disk` e indica un directorio nuevo.
Comprueba antes los nombres con `inspect`. La copia de `web` del ejemplo anterior solo contiene `vda`.
El siguiente ejemplo usa otra copia con dos discos y crea `vda.raw` y `vdb.raw` en `/srv/discos`.

```sh
virtkeep restore -disk vda -disk vdb 5e6f7890 /srv/discos
```

Cada orden `browse` ocupa el terminal hasta que termina la sesión. Usa otro terminal para copiar archivos y
pulsa Ctrl+C en el primero para desmontar. Con `-raw`, abre las imágenes en una VM aislada y en modo de
solo lectura. Consulta las [opciones de montaje](RECOVERY_DESIGN.md#montaje-del-sistema-de-ficheros).

`mount` admite las mismas opciones que `browse`, incluidas `-raw`, `-at`, `-secondary` y `-mount`.
Usa un directorio vacío y privado. Para elegir una partición puedes ejecutar
`virtkeep mount -mount /dev/sda4:/:ro,norecover web /mnt/web` si esa es la partición NTFS.
`mounts`, la consulta MCP `list_mounts` y `unmount` funcionan con el mismo usuario, espacio de nombres de
montaje y directorio temporal (`TMPDIR`) de la sesión. No necesitan acceso al fichero de configuración.
El proceso sigue sujeto al límite de tiempo y a las políticas de cierre de sesión del sistema.

`backup -dry-run` consulta libvirt y el repositorio sin arrancar VM, alterar checkpoints, escribir copias ni enviar
avisos. Puedes combinarlo con `-compare` o indicar las VM por nombre. Muestra la capacidad total de los discos, el
volumen de lectura completa si aplica y el espacio libre en `backup.directory`. El resultado es una previsión. Solo al
iniciar la captura se puede confirmar que el bitmap es utilizable y saber qué bloques han cambiado.

Por defecto, la copia falla si la VM está apagada. Con `powered_off: start`, virtkeep comprueba que puede abrir
el repositorio antes de arrancarla en pausa. Si el nombre pasa a identificar otro UUID, la copia se interrumpe
sin arrancar ni copiar la sustituta. Consulta [VM apagadas](BACKUP_DESIGN.md#7-vm-apagadas).

Para `restore` puedes indicar el ID que muestra `snapshots` o usar `-latest` o `-at` junto al nombre o UUID
de la VM. El destino debe ser nuevo. En `mount` y `browse` basta el nombre para elegir la última copia completa.

En `snapshots`, `-from` y `-to` incluyen ambos límites. Para una fecha sin hora, incluido `yesterday`,
`-from` toma el primer instante de ese día local y `-to` el último. Con `-latest` se muestra el último punto de cada VM
dentro del intervalo, aunque esté incompleto. Así se puede detectar un fallo reciente aunque aún
se pueda restaurar una copia anterior. Para ver solo las copias con resultado `ok` usa `-only-valid`.
Para ver los fallos y los resultados desconocidos usa `-only-errors`. Son excluyentes y se aplican antes
de `-latest`. Por ejemplo, `virtkeep snapshots -only-valid -latest web` muestra el último punto
completo de esa VM según el catálogo.

La columna `RESULT` de `snapshots` y el campo `result` de JSON y MCP describen cada punto del repositorio.
`ok` indica que la VM y la ejecución están identificadas y el número de archivos coincide con el anunciado.
`failed` indica que faltan archivos y `unknown` que los datos disponibles no permiten confirmarlo.
Un fallo sin snapshot no deja ninguna entrada en el catálogo.

Para buscar problemas en todo el repositorio, empieza sin indicar una VM ni usar `-latest`.

```sh
virtkeep snapshots -json -only-errors
```

Revisa `snapshot`, `result`, `uuid` y `run` en cada fila. Al filtrar por VM o usar `-latest` se omiten los
puntos que carecen de un identificador inequívoco de VM o de ejecución. Incluso `inspect -allow-incomplete`
necesita ambos. Dos valores distintos de `files` dan el resultado `unknown`. La consolidación conserva ese
punto y se descarta como padre de incrementales. Repetir una etiqueta con el mismo valor es válido.

En `status`, `LATEST POINT` y `RESULT` (`latest_time` y `latest_result` en JSON) describen el punto más reciente
registrado. `STATE`, la antigüedad y el ID corresponden a la última copia completa. Por ejemplo, si tras una copia
completa reciente se guarda una parcial, pueden aparecer a la vez `state=ok` y `latest_result=failed`.

`status -json` imprime la lista y termina con código 1 si alguna VM carece de copia completa (`never`) o si su
última copia completa supera el límite de antigüedad o se adelanta más de una hora al reloj (`late`).
El límite predeterminado es de 26 horas. `-max-age` sustituye a `backup.max_age` en esa consulta.
Si la VM tiene un `max_age` positivo, prevalece sobre ambos.
Si dos nombres configurados corresponden al mismo UUID, `status -json` termina con código 1 y deja vacía
la salida estándar. Consulta la salida de error para ver los dos nombres y el UUID.

Para recuperar, usa `-latest` (equivale a `-at latest`) o `-at` con una fecha u hora límite incluida.
Se elige la última copia completa hasta ese momento, incluso si es de un día anterior. Una fecha sin hora
abarca el día entero. Por ejemplo, `-at yesterday` incluye las copias hasta el final de ayer.
Si no hay una copia completa que cumpla el límite, la operación falla.

`-at`, `-from` y `-to` usan la hora local del servidor, salvo que indiques el desplazamiento UTC en formato RFC 3339.
`12h` resta doce horas transcurridas. `2d` y `1w` retroceden dos días o una semana a la misma hora local.
Si el reloj se saltó esa hora, virtkeep rechaza la selección. Cuando el reloj se atrasa, el desplazamiento permite
distinguir las dos apariciones de una misma hora. Este ejemplo lista las copias entre la primera y la segunda vez
que el reloj marcó las 02:30 en Madrid, con una hora de diferencia.

```sh
virtkeep snapshots -from 2026-10-25T02:30:00+02:00 -to 2026-10-25T02:30:00+01:00 web
```

Si se descartan puntos más recientes de la VM dentro del plazo, se muestran sus ID, fechas y resultados
junto al punto elegido. Con un ID explícito nunca se cambia de copia. Antes de montar o restaurar se
comprueban el manifiesto, el listado de archivos y los tamaños de las regiones. Un error en esta
comprobación detiene la operación, aunque el catálogo indique `ok`.

**Rescate de una copia incompleta**. Sustituye `deadbeef` por el ID de la copia que quieres examinar.
Puede ser un prefijo único de al menos ocho caracteres. Usa un directorio de montaje vacío.

```sh
virtkeep snapshots -only-errors web
virtkeep inspect -allow-incomplete deadbeef
virtkeep mount -allow-incomplete -raw deadbeef /mnt/consulta
virtkeep unmount /mnt/consulta
virtkeep restore -allow-incomplete -disk vda deadbeef /srv/rescate.raw
```

El diagnóstico indica cuántos archivos se esperaban, cuántos se guardaron y qué discos tienen regiones
ausentes o de tamaño incorrecto. `RECOVERABLE=true` solo confirma la estructura del disco. Para leer
archivos puedes omitir `-raw` o usar `browse`. El montaje es de solo lectura y puede fallar si el sistema
de archivos necesita una región dañada. Las regiones perdidas devuelven un error de E/S.

`-allow-incomplete` exige un ID, sin `-at` ni `-latest`. Solo se restauran discos explícitos con todas sus
regiones válidas. Si falla uno de los elegidos, se rechaza la selección. No permite restaurar ni definir una
VM completa. El rescate requiere un manifiesto legible que corresponda a la VM y ejecución de la copia.

Para reservar tiempo para el rescate antes de consolidar, por ejemplo, configura
`retention: {last: 7, keep_incomplete: 24h}`. El plazo se cuenta desde la fecha de cada copia parcial y
requiere alguna cantidad positiva de copias completas. Por defecto, la próxima consolidación puede retirar
las parciales. Revisa antes `virtkeep consolidate -dry-run`.

Asigna un valor a cada regla de retención, tanto en la política general como en la de cada VM. Para desactivar
una regla, omítela o indica cero, por ejemplo `daily: 0` o `keep_incomplete: 0s`. Si dejas solo un comentario
tras la clave, YAML le asigna un valor nulo y virtkeep rechaza el fichero antes de abrir el repositorio.
En una VM, `retention: {}` conserva todas sus copias.

Para usar `consolidate`, configura una política de retención. Para `replicate`, configura los
[repositorios secundarios](RESTIC_DESIGN.md#8-replicación).
Omite `secondaries` o escribe `secondaries: {}` solo si no tienes réplicas que proteger. Dejar únicamente
comentarios bajo `secondaries:` invalida la configuración.

En el principal, `consolidate` conserva las copias pendientes de envío a cualquier secundario protegido.
Si no puede consultar alguno de ellos, falla antes de borrar. Para un disco rotatorio usado como réplica
puedes indicar `protect_pending: false` en ese secundario. El principal dejará de consultarlo al consolidar
y podrá borrar copias antes de que lleguen al disco. `replicate` sigue usándolo.

Si el secundario se llama `usb`, comprueba su protección y revisa qué borraría el principal antes y
después de replicar. Ambas simulaciones conservan las copias.

```sh
virtkeep repositories -json      # consulta protect_pending de usb en la configuración
virtkeep consolidate -dry-run    # simula el borrado en el principal
virtkeep replicate               # envía lo pendiente a todos los secundarios configurados
virtkeep snapshots -secondary usb
virtkeep consolidate -dry-run    # vuelve a revisar el principal tras replicar
```

Para las VM activas, `doctor` intenta leer NVRAM y TPM y comprueba el paso hasta `backup.directory` con el
UID y GID de QEMU. La comprobación de paso usa los bits de modo. No evalúa ACL ni grupos suplementarios.

Con `machines` configurado, `doctor` y `status` avisan por stderr si falta alguna VM local, incluso apagada.
Usa `exclude_machines: [example-lab]` para silenciar ese aviso. La selección de copias se mantiene.

Para copiar VM locales automáticamente sin listarlas una a una, añade la sección `discover` (`discover: {}` selecciona
todas las VM activas que no estén en `exclude_machines`). Puedes filtrar por `state` (`running` o `all`), patrones
glob en `include`/`exclude` y `tags`. Las etiquetas se leen de palabras `virtkeep:<etiqueta>` en `<title>` o
`<description>` de libvirt o de `<tags><tag>...</tag></tags>` en `<metadata>` bajo
`https://github.com/inode64/virtkeep`. Las entradas de `machines` conservan su orden y opciones; `virtkeep list -json`
muestra las etiquetas detectadas (`tags`).

**Compatibilidad**. Actualiza también los equipos de restauración y verificación antes de generar copias con
[manifiesto v2](docs/adr/0009-manifiesto-v2.md). Esta versión sigue leyendo las copias v1.

`inspect` acepta un ID o un prefijo único de al menos ocho caracteres y admite `-secondary`. Lee el manifiesto
y contrasta el UUID de la VM y el ID de ejecución con las etiquetas del snapshot. Si difieren, detiene la
inspección incluso con `-allow-incomplete`. Esa opción comprueba además el listado de archivos y los tamaños de las
regiones. La consulta MCP `inspect_snapshot` devuelve el mismo detalle. Los tamaños JSON se expresan en bytes.

`verify` comprueba la estructura del repositorio elegido. Incluso con `-snapshot`, `-read 5%` toma la muestra
del conjunto del repositorio. Para leer todos los datos de una copia completa, usa `verify -snapshot ID -restore`
con su identificador o un prefijo único de al menos ocho caracteres. Al usar `-snapshot`, omite los nombres
de VM y `-all`. La prueba usa por defecto `backup.directory` y borra los temporales sin arrancar la copia.

Sin nombres de VM ni ID de snapshot, `verify` enumera por orden de configuración las VM sin copias de este
hipervisor y comprueba las demás. También falla si una VM solo tiene copias incompletas.
Con `-all`, si una copia está dañada, `verify` sigue comprobando las copias completas anteriores.

`list`, `repositories`, `snapshots`, `inspect`, `status` y `mounts` admiten `-json`.

`doctor`, `backup` (también con `-dry-run`), `list` y `restore -define` necesitan el libvirt local.
Lo mismo ocurre con sus equivalentes en MCP, entre ellos `list_machines`, `preview_backup` y `test_notifications`.

Las VM de la configuración son las del propio hipervisor. Para mantener todas las VM del repositorio desde otro
equipo, omite `machines` o escribe `machines: []`. Esto se aplica a `consolidate`, `replicate`, `verify` y `status`
sin selección explícita. Dejar solo comentarios bajo `machines:` o un elemento de la lista vacío es un error.
Usa `virtkeep consolidate -dry-run` para comprobar qué copias eliminaría la política.

Si cambias el nombre de una VM, sustituye el anterior en `machines`. Deja una sola entrada por VM.
Estas cuatro órdenes usan el UUID de libvirt para incluir las copias anteriores, incluso si la VM está apagada.
Cuando libvirt no proporciona el UUID, virtkeep busca el nombre en las copias de este equipo.
Si esa búsqueda encuentra varios UUID, la orden se detiene. Si no encuentra ninguno, `status` indica `never`.

Por ejemplo, tras cambiar el nombre de `site` a `web`, compara `host`, `machine` y `uuid` en el historial.
Esta consulta funciona aunque ambos nombres sigan en la configuración.

```sh
virtkeep snapshots -json site web
```

Si ambos nombres corresponden al mismo UUID local, conserva la entrada de `web` con las opciones de copia
y retención que quieras aplicar. Repite `virtkeep status -json`. Los snapshots anteriores conservan sus nombres.

En `consolidate`, `replicate` y `verify` puedes usar el nombre configurado localmente, el del último punto
o el UUID de la VM. Varios argumentos para una misma VM seleccionan su historial una sola vez. Si el nombre
corresponde a varias VM, usa el UUID para elegir una. Si hay una política de retención, comprueba qué
se borraría con `virtkeep consolidate -dry-run` y los mismos argumentos de máquina.

`snapshots` y la consulta MCP `list_snapshots` buscan en el historial de todos los UUID que han usado el nombre
solicitado. MCP devuelve hasta 50 puntos por defecto. La CLI no tiene ese límite.
Para `browse -at` también sirve un nombre posterior a la fecha buscada. Si el nombre aparece con
varios UUID, elige uno por UUID. La navegación requiere las etiquetas `vm` y `run` del snapshot.

### Avisos

- Cada VM puede tener una dirección en `healthchecks` que recibe el inicio, el resultado y el final del log de la
  copia. La sección `healthchecks` de la raíz admite direcciones independientes para `consolidate`, `prune`, `verify` y
  `replicate`.
- Los canales de `notifiers` reciben los fallos de las copias y de esas tareas de mantenimiento por correo,
  Slack, Telegram o webhook. Ejecuta `virtkeep status -notify` para avisar si hay VM sin copias o con copias atrasadas,
  o si falla la consulta de antigüedad. Cada ejecución que encuentra un problema vuelve a avisar.

Si otra copia mantiene el bloqueo de la VM, `backup` omite esa máquina, la incluye en el resumen y termina
con código 1. Si está configurado, Healthchecks recibe el registro en `/log` sin cambiar el estado del check.
El aviso `backup_failed` solo incluye los fallos. Una omisión por sí sola no genera ese aviso.

`virtkeep doctor -notify` envía un mensaje de prueba a cada canal de `notifiers`. Los checks de Healthchecks
quedan intactos. Protege las URL de los webhooks y de los checks como contraseñas. Si un servicio HTTP rechaza
un mensaje, virtkeep muestra el código y una descripción estándar porque el texto del servidor puede incluir la URL.

### Asistentes de IA

`virtkeep mcp` atiende consultas de solo lectura por defecto. Puedes conectarlo a Claude Code con esta orden.

```sh
claude mcp add virtkeep -- ssh root@hipervisor virtkeep mcp
```

Usa `list_repositories` para conocer los nombres de los secundarios sin mostrar direcciones ni credenciales.
En `list_snapshots`, `inspect_snapshot` y `get_status` puedes pasar `{"secondary":"usb"}` junto a los demás
argumentos, como en `virtkeep snapshots -secondary usb`. Omite `secondary` para usar el principal.
MCP rechaza `null` en `secondary`, `machines` y `file_systems`. Omitir `machines` o enviar `[]` aplica
la selección predeterminada de la herramienta.

En `list_snapshots`, `{"machines":["web"],"from":"1w","to":"yesterday","latest":true}` elige el último
punto de cada UUID en ese intervalo. Añade `"only_valid":true` o `"only_errors":true` para filtrar por
resultado antes de elegir el último punto. La respuesta indica el número de coincidencias en `total`
y devuelve las 50 más recientes en `snapshots`, de la más antigua a la más nueva. Usa un `limit`
positivo para cambiar esa cantidad. Para diagnosticar una copia parcial usa
`inspect_snapshot` con `{"snapshot":"deadbeef","allow_incomplete":true}`.

En `get_status`, usa `{"max_age":"26h"}` para fijar el límite general de antigüedad. Revisa `state` y
`latest_result` en cada elemento de `machines`. Una consulta MCP correcta puede devolver VM en estado
`late` o `never`. Dos nombres configurados para un mismo UUID local producen un error de herramienta.

`preview_backup` y `preview_consolidation` ejecutan las vistas previas de `backup` y `consolidate` con
`-dry-run`. Aceptan una lista `machines`. La primera admite las políticas de copia, por ejemplo
`{"machines":["web"],"staging":"never","region_size":"2MiB"}`. La segunda admite `secondary`.
`doctor` comprueba el entorno sin enviar avisos. `get_version` y `get_completion` devuelven la versión y
el guion de Bash.

Omite los selectores opcionales para usar los valores predeterminados. Por ejemplo, omite `from` para
quitar el límite inicial de fechas. Una cadena vacía es un error. En `preview_backup` y `backup`, indica
enteros positivos en `parallel` y `parallel_full` u omítelos para mantener los límites de la configuración.

#### Operaciones con escritura

Para permitir acciones a un cliente de confianza, inicia el servidor con `virtkeep mcp -allow-write`.
El cliente actúa con los permisos del servidor. Puede crear y borrar copias. Conserva la configuración,
el programa de Restic y la conexión a libvirt bajo control del administrador.

| Acción MCP | Orden equivalente |
| --- | --- |
| `backup` | `backup` con las opciones de la vista previa |
| `replicate` | `replicate` a secundarios configurados, con `secondary` y `parallel` opcionales |
| `verify` | `verify` con `machines`, `secondary`, `all_secondaries`, `parallel`, `snapshot`, `all`, `read`, `restore` |
| `consolidate` | `consolidate`, con `prune` activado por defecto |
| `prune` | `prune` para liberar espacio tras borrados aplazados, con `secondary` opcional |
| `mount` | `mount` en segundo plano, responde cuando el montaje está listo |
| `browse` | `browse` hasta cancelar la petición, desmontar o alcanzar el límite |
| `unmount` | `unmount` para cerrar una sesión por su directorio |
| `restore` | `restore` de VM, metadatos (`meta_only`) o discos, con `dry_run`, `format`, `name` y `define` |
| `notify_status` | `status -notify` |
| `test_notifications` | `doctor -notify` |

Para probar una restauración, llama a `verify` con `{"snapshot":"1a2b3c4d","restore":true}` y un ID de
`list_snapshots`. Omite `machines` y `all`. Para inspeccionar todas las copias completas de una VM,
usa `{"machines":["web"],"all":true}`.

Para aplicar la retención a `web`, elige uno de los repositorios de la tabla. Revisa los puntos que muestra
`preview_consolidation` antes de llamar a `consolidate` con los mismos valores de `machines` y `secondary`.
Cada petición elige su repositorio. Omitir `secondary` al confirmar selecciona el principal, incluso después
de una vista previa sobre `usb`.

| Repositorio | Herramienta | Argumentos |
| --- | --- | --- |
| Principal | `preview_consolidation` | `{"machines":["web"]}` |
| Principal | `consolidate` | `{"machines":["web"],"confirm":true,"prune":false}` |
| usb | `preview_consolidation` | `{"secondary":"usb","machines":["web"]}` |
| usb | `consolidate` | `{"secondary":"usb","machines":["web"],"confirm":true,"prune":false}` |

Al confirmar se vuelve a calcular la retención y se borran los puntos seleccionados. Con `prune` a `false`
se aplaza la liberación de espacio. Si tu cliente no encuentra ninguna VM, detén la operación antes de
confirmar. Una lista vacía puede seleccionar todas las VM del repositorio.

#### Recuperación por MCP

Elige un directorio existente del usuario del servidor, sin permiso de escritura para el grupo ni para otros.
Por defecto es `recovery` dentro de `backup.directory`, que hay que crear antes con modo 700. Para elegir otro al
arrancar el servidor, usa `-recovery-root`. Por ejemplo, para un servidor local iniciado como root puedes preparar el
destino así.

```sh
install -d -m 700 /srv/recuperacion
virtkeep mcp -allow-write -recovery-root /srv/recuperacion
```

| Herramienta | Argumentos de ejemplo |
| --- | --- |
| `mount` | `{"machine":"web","directory":"consulta","limit":"1h","file_systems":["/dev/sda2"]}` |
| `list_mounts` | `{}` |
| `unmount` | `{"directory":"consulta"}` |
| `restore` | `{"snapshot":"1a2b3c4d","disks":["vda"],"destination":"disco.raw"}` |
| `restore` | `{"snapshot":"5e6f7890","disks":["vda","vdb"],"format":"qcow2","destination":"discos"}` |
| `restore` | `{"machine":"web","latest":true,"destination":"ultima"}` |
| `restore` | `{"machine":"web","at":"yesterday","destination":"ayer"}` |
| `mount` | `{"machine":"deadbeef","directory":"consulta","allow_incomplete":true,"raw":true}` |
| `restore` | `{"snapshot":"deadbeef","destination":"rescate.raw","allow_incomplete":true,"disks":["vda"]}` |

Las respuestas de recuperación incluyen `selected`, `skipped` y `warnings` junto a `output`. Los avisos dicen también
qué le falta a la VM restaurada o qué sigue cogiendo del anfitrión original. Para el rescate, `allow_incomplete`
aplica las mismas restricciones que en la CLI.

En `restore` elige `snapshot` o bien `machine` con `at` o `latest: true`. Omite `disks` para recuperar la VM entera
o indica uno o más nombres de disco no vacíos. `"disks": []`, `"disks": null` y los nombres vacíos son errores.
Omite `format` para usar los mismos valores predeterminados que en la CLI. Una cadena vacía es un error. El ejemplo de
dos discos crea `discos/vda.qcow2` y `discos/vdb.qcow2` bajo el directorio de recuperación.

Para `mount` y `browse` puedes omitir ambos selectores de tiempo. `at` admite los mismos valores que en la CLI.
En `file_systems`, `null` y los elementos vacíos son errores; omítelo para que `guestmount` inspeccione el invitado.

`mount` y `browse` aceptan también el ID del snapshot en `machine` sin selectores y `raw: true` para ver
las imágenes. La sesión de `mount` continúa al terminar la petición. Usa `unmount` para liberar el repositorio.
La consulta `list_mounts` incluye las sesiones locales del usuario. MCP solo puede montar, desmontar o
restaurar directamente bajo el directorio elegido. Los nombres de destino deben tener un único componente.
Los montajes se abren en solo lectura y las restauraciones nunca sobrescriben archivos.

### Repositorio

Inicializa cada repositorio nuevo una sola vez con `restic init`. El YAML puede contener credenciales y
elegir órdenes que se ejecutan como root. Guarda el fichero con permisos `0600` o `0640`. Virtkeep lo
rechaza si el grupo puede escribir en él o si concede cualquier permiso a otros usuarios.

Indica el destino principal en `restic.repository`. Una ruta local debe ser absoluta. Este ajuste tiene
prioridad sobre `RESTIC_REPOSITORY` y `RESTIC_REPOSITORY_FILE`. Para usar una de esas variables, omite
`repository` y define la variable en el entorno del proceso que ejecuta virtkeep. Si la sección no tiene
otros ajustes, omítela o escribe `restic: {}`. Dejar `restic:` o `repository:` sin valor o escribir
`repository: ''` detiene la orden antes de arrancar Restic. Cada secundario necesita su propio destino.

Antes de programar el mantenimiento, ejecuta estas comprobaciones con el mismo usuario y entorno que la tarea.
`repositories` lee la configuración sin conectarse ni mostrar direcciones. Compara el equipo y los
identificadores que muestra `snapshots` con los de copias conocidas. Si hay una política de retención,
la última orden muestra qué se borraría.

```sh
config=/etc/virtkeep/virtkeep.yaml
virtkeep repositories -config "$config" -json
virtkeep snapshots -config "$config" -latest
virtkeep consolidate -config "$config" -dry-run
```

### Límites

- Al actualizar desde una versión sin [huellas de imagen](docs/adr/0006-continuidad-de-imagenes.md), la primera
  copia será un FULL. Si Linux no identifica los ficheros de toda la cadena, cada copia de esa VM será un FULL.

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
| `apparmor_parser` | Lo necesita `doctor` para las VM activas con perfiles dinámicos de AppArmor |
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
| [`modelcontextprotocol/go-sdk`](https://github.com/modelcontextprotocol/go-sdk) | Consultas y acciones MCP |
| [`google/jsonschema-go`](https://github.com/google/jsonschema-go) | Esquemas de entrada de MCP |

## Por qué no virtnbdbackup

[virtnbdbackup](https://github.com/abbbi/virtnbdbackup) usa la misma API de libvirt y es un proyecto maduro. virtkeep
existe porque busca otra cosa:

- **Un solo binario**, sin intérprete de Python ni sus módulos en el hipervisor.
- **Restic como almacén**: cifrado, deduplicación entre VM, destinos remotos y retención sin formato propio.
- **Puntos de recuperación independientes.** Puedes restaurar cada incremental directamente, incluso después de
  borrar los snapshots anteriores.

En la [prueba local](docs/PERFORMANCE.md#comparación-con-virtnbdbackup), virtkeep tardó más y consumió más CPU
que virtnbdbackup con la misma carga. Restic consumió la mayor parte de ese tiempo de CPU.

## Documentación

- [`SPEC.md`](SPEC.md): requisitos y criterios de aceptación.
- [`ARCHITECTURE.md`](ARCHITECTURE.md): componentes, flujo y estructura del código.
- [`BACKUP_DESIGN.md`](BACKUP_DESIGN.md): copias continuas, checkpoints y fallos.
- [`RESTIC_DESIGN.md`](RESTIC_DESIGN.md): modelo de regiones, repositorios y consolidación.
- [`RECOVERY_DESIGN.md`](RECOVERY_DESIGN.md): restauración y navegación por archivos.
- [`docs/PERFORMANCE.md`](docs/PERFORMANCE.md) recoge tiempos de copia y recuperación, ajustes NFS y la comparación
  con virtnbdbackup.
- [`docs/COMPATIBILITY.md`](docs/COMPATIBILITY.md): versiones probadas y qué queda por comprobar.
- [`ROADMAP.md`](ROADMAP.md): fases y criterios de salida.

## Desarrollo

[`AGENTS.md`](AGENTS.md) tiene las reglas para cambiar el código.

```sh
make tools   # instala en bin/ las versiones fijadas en tools/versions.mk
make check   # análisis estático, seguridad, documentos, compilación y pruebas
make fmt     # corrige el formato; «go fix -tags=integration ./...» aplica lo que propone fix-check

make tools-integration   # instala rest-server en bin/
make test-integration    # copias reales con un libvirt propio; unos tres minutos y 3 GB de memoria
make test-system         # las mismas como root, con QEMU en otro usuario; AS_ROOT=... si no se usa sudo
```

Con `VIRTKEEP_GUEST_IMAGE=<imagen qcow2>` se prueban la restauración y el arranque de un invitado real, la
congelación con un agente de prueba y, si está instalado `guestmount`, la navegación por sus archivos.
El hipervisor necesita `mkisofs`. Usa una imagen de Alpine Linux con UEFI, cloud-init, Python 3 y herramientas
de ext4.

`make tools` necesita Go, Python 3, Node.js y pnpm 12. `make check` revisa también las unidades de systemd si encuentra
`systemd-analyze`. Las mismas comprobaciones se ejecutan en GitHub Actions, junto con CodeQL
cuando el repositorio es público. Las pruebas de integración no se ejecutan allí: necesitan KVM, QEMU, libvirt, FUSE y
Restic. `make test-system` no toca el libvirt del equipo: usa uno propio, con ficheros y dispositivos privados. Las
versiones probadas están en [`docs/COMPATIBILITY.md`](docs/COMPATIBILITY.md).

### Paquetes de la versión

Con `dpkg-deb` instalado, ejecuta `make release VERSION=v1.0.0` en el commit correspondiente. Crea el archivo
comprimido, el paquete Debian y `SHA256SUMS` en un directorio nuevo `bin/release`. Para conservar una compilación
anterior, elige otro directorio de salida con `BUILD_DIR`. Al publicar una versión en GitHub se ejecutan las
comprobaciones y se generan los paquetes a partir de su etiqueta.

## Licencia

[Apache License 2.0](LICENSE).
