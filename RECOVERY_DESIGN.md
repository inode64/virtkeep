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

El formato de trabajo es raw. Para qcow2 se usa `qemu-img convert`, ya presente en el hipervisor. No implementar un
parser qcow2.

## 3. Restaurar una VM

`virtkeep restore <snapshot> <directorio>` crea el directorio con `<disco>.raw`, `nvram.fd`, `tpm/`, `domain.xml` y
`manifest.json`, y lo borra si algo falla. El XML es el original: todavía hay que cambiar a mano las rutas, el formato
de los discos y, si la VM original sigue existiendo, el nombre, el UUID y las direcciones MAC. Falta:

- Restaurar todos los discos del punto, la NVRAM y el estado del TPM.
- Generar el XML con las rutas nuevas y mostrarlo. Definir el dominio solo si se pide.
- Con otro nombre, generar un UUID y direcciones MAC nuevos, para poder probar la copia sin chocar con la original.
- No recrear los checkpoints: el primer backup de la VM restaurada es un FULL.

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
