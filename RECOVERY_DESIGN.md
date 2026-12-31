# Diseño de recuperación y navegación por archivos

## 1. Principios

- Un punto de recuperación es un snapshot. No hay cadenas que resolver.
- Las selecciones de VM por fecha o última copia fijan un ID antes de leer el manifiesto
  ([ADR 15](docs/adr/0015-seleccion-temporal.md)). Una fecha incluye hasta el último instante de ese día local.
  Una hora que el reloj se saltó detiene la selección antes de consultar el catálogo
  ([ADR 21](docs/adr/0021-limites-del-dia-local.md)).
- El repositorio basta para restaurar o navegar: no se necesita el hipervisor original ni ningún estado local.
- Nunca se modifica la VM original salvo petición explícita.

### Selección y rescate

Para identificar un punto se exige un único valor de `vm` y de `run`, incluso al pedir el rescate por ID
([ADR 27](docs/adr/0027-etiquetas-contradictorias.md)).
El catálogo permite elegir entre puntos completos y avisar de los incompletos omitidos hasta la fecha
indicada. La CLI y MCP comprueban después la identidad del manifiesto, la definición, el recuento y las
rutas y tamaños de las regiones mediante el listado de Restic. Si falla el punto elegido se detienen.
El [ADR 16](docs/adr/0016-rescate.md) limita el rescate a un ID explícito y a discos concretos en
`restore`. En el montaje se devuelve `EIO` si falta o tiene tamaño incorrecto una región anunciada, o si no es un
fichero regular: el listado tampoco cuenta los enlaces, que mostrarían otros datos del snapshot.
Solo las regiones declaradas de ceros en el manifiesto se leen como ceros.

## 2. Restaurar un disco

Con un solo `-disk`, el destino es un fichero nuevo. Al seleccionar discos se usa raw por defecto,
independientemente de la extensión. Se puede indicar `-format raw` o `-format qcow2`.
En MCP, `disks` debe contener al menos un nombre no vacío si se incluye. Una lista vacía o nula, un nombre
vacío en `-disk`, `-mount`, `disks` o `file_systems`, `file_systems: null` y un formato vacío se rechazan
antes de leer el repositorio ([ADR 24](docs/adr/0024-opciones-de-restauracion-vacias.md)).

1. Localizar el snapshot y leer su manifiesto. Rechazar versiones desconocidas, listas de discos vacías y nombres
   repetidos ([ADR 5](docs/adr/0005-validacion-de-discos.md)).
2. Crear el destino, un fichero nuevo con el tamaño virtual exacto. Si ya existe algo con ese nombre, es un error: no
   hay ninguna opción para sobrescribirlo ni para escribir en un dispositivo de bloques.
3. Leer `restic dump --archive tar` y escribir cada región en su posición. No hace falta espacio para una segunda copia.
4. Dejar sin escribir las regiones ausentes: en un fichero nuevo son huecos, que se leen como ceros.
5. Comprobar que han llegado exactamente las regiones que anuncia el manifiesto y el código de salida de Restic, y
   sincronizar el destino. Si algo falla, borrarlo.

Los nombres del tar son datos de entrada: validar disco, índice y longitud antes de calcular la posición.

El formato de trabajo es raw. Para qcow2 (`-format qcow2`) se escribe un raw disperso y se convierte con `qemu-img
convert`, ya presente en el hipervisor: durante la conversión hace falta espacio para los dos. No implementar un parser
qcow2.

Con varios `-disk`, el destino es un directorio nuevo con `<disco>.raw` o `<disco>.qcow2`. Si falla uno, se borran todos:
los discos de una copia son del mismo instante y sirven juntos.

## 3. Restaurar una VM

`virtkeep restore <snapshot> <directorio>` crea un directorio con las imágenes `<disco>.qcow2`, `domain.xml`,
`domain.original.xml` y `manifest.json`. También recupera `nvram.fd` y `tpm/` si se guardaron en la copia.
Con `-dry-run` (o `dry_run: true` en MCP) valida el snapshot sin bloquear el repositorio, calcula el tamaño virtual,
los datos presentes y el pico temporal (incluido el fichero intermedio raw al convertir a qcow2) y comprueba el
espacio libre y el estado del destino sin escribir ficheros.
Con `-meta-only` (o `meta_only: true` en MCP) se restauran únicamente esos metadatos sin descargar ni escribir
ningún disco; es incompatible con `-disk` y `-define`.
En MCP se omite `disks` para recuperar la VM entera. Si falla la restauración, se borra el directorio.
La opción `-define` necesita libvirt y se ejecuta una vez restaurados los ficheros.

- `domain.xml` es la definición adaptada a los ficheros nuevos y `domain.original.xml`, la de la VM original. La
  adaptada no contiene ninguna ruta de los discos, la NVRAM ni el TPM de la original: dos VM que escriben en el mismo
  disco lo destruyen.
- Lo que la VM tenía y el backup no (discos excluidos, imágenes de CD, dispositivos SCSI del host, memoria guardada en un
  fichero) se quita de la definición y se avisa.
- Los directorios que el anfitrión comparte con la VM no están en el backup, pero siguen en la definición: una copia
  arrancada en el mismo equipo usa los mismos que la original.
- El núcleo, el `initrd` y el `dtb` de un arranque directo y el secreto de libvirt que cifra el TPM también siguen en la
  definición, y se avisa: en otro equipo hay que llevarlos aparte para que la VM arranque.
- Con `-format raw` se quitan también las opciones que libvirt solo admite en qcow2.
- `-name NOMBRE` da a la VM otro nombre, UUID, direcciones MAC y CID de vsock, para probar la copia junto a la original.
  El `genid` cambia siempre, porque el invitado vuelve a un instante anterior.
- Si el TPM no tenía `source`, el XML sigue dejando la ubicación en manos de libvirt. En una restauración manual,
  o si `-define` no consigue dar de alta la VM, se avisa de que `virsh define` por sí solo no instala el estado
  extraído en `tpm/`. Debe estar instalado antes del primer arranque para que el invitado conserve las claves.
- `-define` da de alta la VM en libvirt sin arrancarla y copia el estado del TPM donde libvirt lo busca. Se niega si ya
  existe otra con el mismo nombre o UUID; los ficheros restaurados se conservan.
- Los discos son qcow2 (`-format raw` para raw), porque sin qcow2 no hay incrementales. Los checkpoints no se recrean: el
  primer backup de la VM restaurada es un FULL.
- El directorio debe estar en una ruta que QEMU pueda atravesar. Los ficheros se crean con permisos solo para su dueño y
  libvirt los cede a QEMU al arrancar.

## 4. Navegar por los archivos

`virtkeep browse <vm> <directorio>` deja la estructura de archivos del invitado en un directorio, para usarla con las
herramientas habituales (`ls`, `cp`, `diff`). Sirve la última copia completa, la anterior a una fecha con `-at` o un
snapshot concreto. La sesión dura hasta Ctrl+C, hasta que alguien desmonta el directorio o hasta el límite (`-limit`,
8 horas).

```text
repositorio ──► restic mount ──► <disco>.raw ──► sistema de ficheros del invitado
                 (regiones)      (FUSE propio)   (guestmount)
```

1. Montar solo ese snapshot con `restic mount` como subproceso.
2. Exponer por FUSE un fichero `<disco>.raw` de solo lectura por disco: une las regiones y devuelve ceros en las
   ausentes. Cada región se lee cuando se pide. No hay caché propia: ya la tienen el kernel y Restic.
3. Montar encima los sistemas de ficheros del invitado con `guestmount --ro`.
4. Al terminar, desmontar en orden inverso. No importa que alguien siga dentro: se separa del árbol de directorios, y es
   de solo lectura, así que no se pierde nada.

Al cerrar el terminal o perder la conexión también se desmonta todo, salvo que se use `nohup`: entonces la sesión sigue.

Con `mount`, otra instancia del mismo binario se separa del terminal y confirma que la copia está disponible.
`mounts` y `unmount` consultan la sesión por un socket temporal. Si una está detenida, por ejemplo con Ctrl+Z, avisan de
ella y atienden a las demás. Ver el [ADR 13](docs/adr/0013-montajes.md).

Los procesos auxiliares no reciben el Ctrl+C del terminal; si lo recibieran, morirían antes de que se desmontase lo que
sirven.

### Montaje del sistema de ficheros

`guestmount` lee el disco dentro de una VM pequeña y resuelve particiones y LVM. Por defecto busca los sistemas de
ficheros del sistema operativo; con `-mount` se eligen, por ejemplo en un disco de datos. Se le pide que ejecute QEMU
directamente: con libvirt lo haría otro usuario, que no puede leer los discos.

Sin `guestmount`, o si no entiende el disco, `-raw` ofrece los ficheros `<disco>.raw` y el usuario decide cómo abrirlos.
virtkeep no monta nunca con el kernel por su cuenta.

Mientras hay una sesión, Restic mantiene su bloqueo compartido: nadie puede borrar copias, y la consolidación espera.
Por eso tiene un límite de tiempo. Si al empezar el repositorio está bloqueado, `browse` y `restore` avisan y
[esperan](RESTIC_DESIGN.md#bloqueos). `mount` espera lo mismo, pero sin avisar.

### Pruebas

- ✔ Dos puntos de la misma VM abiertos a la vez, con ext4: discos idénticos y el mismo archivo con contenido distinto.
- ✔ No se puede escribir, no se puede borrar el snapshot abierto, y al terminar no queda nada montado aunque alguien siga
  dentro.
- ✔ Un Linux real con particiones, en una copia `crash-consistent` (con `guestmount` y `VIRTKEEP_GUEST_IMAGE`).
- ✔ Un disco NTFS creado con `mkntfs`, con un nombre de archivo con tildes (con `guestmount`).
- XFS, Btrfs, LVM y el disco de un Windows en marcha.
- Latencia con un repositorio remoto.

## 5. Prueba de restauración

`virtkeep verify -restore` restaura la última copia completa de cada VM, una tras otra, en un directorio temporal.
Con `-snapshot ID` se prueba una copia concreta y con `-all` se prueban todas las completas de las VM elegidas.
Cada restauración libera el espacio antes de empezar la siguiente.

- Hace lo mismo que `restore`: lee del repositorio todas las regiones, y Restic comprueba el hash de cada fragmento.
- Antes mira que quepa, dejando libre la reserva del directorio de trabajo. Con `-directory` se elige otro.
- La columna `RESTORED` suma los bytes de las regiones presentes, con la longitud real de la última. Excluye los
  huecos y los metadatos. Si el total desborda el contador, la prueba falla antes de escribir.
- Al terminar informa de cuánto ha tardado y borra la VM. Si alguien mata el proceso, la borra la siguiente prueba.
  Solo puede haber una a la vez en cada directorio.

No comprueba que el sistema operativo arranque. Como opción posterior, arrancar la VM restaurada sin red y esperar al
agente del invitado.

- ✔ Un byte dañado en una región: `restic check` sin leer datos no lo ve; la prueba de restauración, sí.

## 6. Seguridad

- Las imágenes de los invitados no son de confianza.
- No montar sus sistemas de ficheros con el kernel del hipervisor por defecto: un sistema de ficheros manipulado puede
  atacarlo. `guestmount` lo aísla en una VM.
- No ejecutar nada de lo que haya dentro.
- Solo lectura siempre; no existe una opción de montaje en escritura. Tampoco se admiten setuid, dispositivos ni
  ejecutables.
- Limitar la duración de la sesión.
