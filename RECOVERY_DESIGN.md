# Diseño de recuperación y navegación por archivos

## 1. Principios

- Un punto de recuperación es un snapshot. No hay cadenas que resolver.
- El repositorio basta para restaurar o navegar: no se necesita el hipervisor original ni ningún estado local.
- Nunca se modifica la VM original salvo petición explícita.

## 2. Restaurar un disco

1. Localizar el snapshot y leer su manifiesto. Rechazar versiones desconocidas.
2. Comprobar que están todas las regiones que no figuran como ausentes.
3. Crear el destino con el tamaño virtual exacto. No sobrescribir sin una opción explícita.
4. Leer `restic dump --archive tar` y escribir cada región en su posición. No hace falta espacio para una segunda copia.
5. Dejar sin escribir las regiones ausentes si el destino es nuevo y disperso; en un dispositivo de bloques, ponerlas a
   cero.
6. Comprobar el recuento de regiones y el código de salida de Restic, y sincronizar el destino.

Los nombres del tar son datos de entrada: validar disco, índice y longitud antes de calcular la posición.

El formato de trabajo es raw. Para qcow2 (`-format qcow2`) se escribe un raw disperso y se convierte con `qemu-img
convert`, ya presente en el hipervisor: durante la conversión hace falta espacio para los dos. No implementar un parser
qcow2.

## 3. Restaurar una VM

`virtkeep restore <snapshot> <directorio>` crea el directorio con `<disco>.qcow2`, `nvram.fd`, `tpm/`, `domain.xml`,
`domain.original.xml` y `manifest.json`, y lo borra si algo falla. No necesita libvirt, salvo con `-define`.

- `domain.xml` es la definición adaptada a los ficheros nuevos y `domain.original.xml`, la de la VM original. La
  adaptada no contiene ninguna ruta de los discos, la NVRAM ni el TPM de la original: dos VM que escriben en el mismo
  disco lo destruyen.
- Lo que la VM tenía y el backup no (discos excluidos, imágenes de CD) se quita de la definición y se avisa.
- `-name NOMBRE` da a la VM otro nombre, UUID, direcciones MAC y CID de vsock, para probar la copia junto a la original.
  El `genid` cambia siempre, porque el invitado vuelve a un instante anterior.
- `-define` da de alta la VM en libvirt sin arrancarla y copia el estado del TPM donde libvirt lo busca. Se niega si ya
  existe otra con el mismo nombre o UUID; los ficheros restaurados se conservan.
- Los discos son qcow2 (`-format raw` para raw), porque sin qcow2 no hay incrementales. Los checkpoints no se recrean: el
  primer backup de la VM restaurada es un FULL.
- El directorio debe estar en una ruta que QEMU pueda atravesar. Los ficheros se crean con permisos solo para su dueño y
  libvirt los cede a QEMU al arrancar.

## 4. Navegar por los archivos

`virtkeep browse <vm> --at <fecha o snapshot>` deja la estructura de archivos del invitado en un directorio, para usarla
con las herramientas habituales (`ls`, `cp`, `diff`).

```text
repositorio ──► restic mount ──► <disco>.raw ──► sistema de ficheros del invitado
                 (regiones)      (FUSE propio)   (guestmount)
```

1. Montar el snapshot con `restic mount` como subproceso.
2. Exponer por FUSE un fichero `<disco>.raw` de solo lectura: une las regiones y devuelve ceros en las ausentes. Cada
   región se lee cuando se pide, con una caché de tamaño limitado.
3. Montar encima los sistemas de ficheros del invitado.
4. Al terminar o al recibir una señal, desmontar en orden inverso y limpiar.

Los pasos 1 y 2 están probados con ext4 y repositorio local (`RESTIC_DESIGN.md`, apartado 4). Falta medir la latencia
con un repositorio remoto.

### Montaje del sistema de ficheros

| Opción | A favor | En contra |
| --- | --- | --- |
| `guestmount --ro` (por defecto) | Aislado en una VM; resuelve particiones y LVM | Hay que instalar libguestfs |
| Kernel (solo con `--kernel-mount`) | No necesita nada más | Expone el kernel; puede chocar con el LVM local |
| Solo `<disco>.raw` | Siempre disponible | El usuario decide cómo abrirlo |

Sin `guestmount`, `browse` ofrece el fichero raw y explica las opciones; no recurre al kernel por su cuenta.

### Pruebas

- ext4, XFS, Btrfs, NTFS, LVM y discos con varias particiones.
- Copias `crash-consistent` con el diario pendiente de aplicar: deben abrirse sin escribir en la copia.
- Dos puntos de la misma VM abiertos a la vez.
- Consolidación mientras hay una copia abierta.

## 5. Prueba de restauración

`virtkeep verify --restore` restaura un punto en un destino temporal y comprueba el resultado. Como opción posterior,
arrancar la VM restaurada sin red y esperar al agente del invitado.

## 6. Seguridad

- Las imágenes de los invitados no son de confianza.
- No montar sus sistemas de ficheros con el kernel del hipervisor por defecto: un sistema de ficheros manipulado puede
  atacarlo. `guestmount` lo aísla en una VM.
- No ejecutar nada de lo que haya dentro.
- Solo lectura siempre; no existe una opción de montaje en escritura.
- Al extraer ficheros sueltos, impedir que las rutas o los enlaces salgan del destino.
- Limitar la caché, el espacio temporal y la duración de la sesión, y registrar quién la abre.
