# virtkeep — especificación de producto

## 1. Objetivo

Herramienta para respaldar de forma continua máquinas virtuales QEMU/KVM administradas por libvirt:

1. **Copiar**: un FULL inicial y después incrementales frecuentes, sin FULL periódicos obligatorios.
2. **Consolidar**: reducir las copias intermedias trabajando solo sobre el repositorio, sin volver a leer la VM.
3. **Almacenar** en Restic, local o remoto, para optimizar el espacio.
4. **Navegar** por la estructura de archivos de cualquier copia.
5. **Restaurar** discos o VM completas.

## 2. No objetivos de la primera versión

- Copiar la memoria RAM o el estado de ejecución.
- Administrar hipervisores a distancia o tener un servidor central.
- VMware, Hyper-V, Xen o Proxmox.
- Arranque instantáneo de una VM desde el backup.
- Consistencia transaccional de aplicaciones.
- Modificar o interpretar el formato interno de Restic.
- Definir un formato de almacenamiento propio (packs o cadenas de deltas).
- Tener una base de datos o un catálogo local.

## 3. Plataforma

- Linux con QEMU/KVM y libvirt. La captura se ejecuta en el propio hipervisor.
- **Un solo binario** en Go, estático (`CGO_ENABLED=0`), para la CLI y cualquier modo futuro.
- Restic como proceso externo. Las herramientas de montaje y conversión necesarias para cada operación se detallan
  en [Dependencias](README.es.md#dependencias).
- Conexión a libvirt por socket Unix con `digitalocean/go-libvirt`.
- Lectura de bloques por NBD, en socket Unix, con `digitalocean/go-nbd`.
- Sin estado local que conservar: solo la configuración. Lo demás se deduce de libvirt y del repositorio.

Las versiones mínimas de QEMU, libvirt y Restic están en [`docs/COMPATIBILITY.md`](docs/COMPATIBILITY.md). No asumir
que todas las combinaciones soportan lo mismo.

### Discos

| Disco | Tratamiento |
| --- | --- |
| qcow2 v3 | FULL e incremental |
| raw, LVM u otro sin bitmap persistente | Lectura completa en cada copia; Restic deduplica lo ya guardado |
| `lun`, `vhostuser` o `shareable` | La copia falla, salvo que se excluya: no se puede capturar en un instante |
| CD-ROM, disquete, `readonly`, o excluido en la configuración | No se copia; se registra en el manifiesto |

## 4. Requisitos funcionales

### FR-001 Descubrimiento

Enumerar los dominios del hipervisor local y sus discos: UUID, nombre, formato, tamaño virtual, origen y si admite
incremental, con el motivo cuando no lo admita.

### FR-002 Backup completo

Seleccionar los discos de cada VM por su nombre de destino en libvirt. `include` limita la copia a los que se
indiquen y `exclude` descarta discos incluso si figuran en ambas listas. Un disco excluido puede estar ausente.
Si falta un disco que sigue seleccionado o la selección no deja ninguno, la copia falla. Las omisiones
intencionadas constan en el manifiesto.

Leer todos los datos asignados de los discos incluidos. Las zonas sin asignar no se leen ni se almacenan.

### FR-003 Incrementales continuos

Tras el FULL inicial, todas las copias son incrementales, con la frecuencia que fije el programador del sistema. Si la
copia anterior de una VM no ha terminado, la nueva se omite y se registra; no se acumulan.

Leer solo las regiones con bloques modificados desde el último checkpoint confirmado de esa VM en el repositorio
elegido. Si no se puede demostrar la continuidad, hacer un FULL y registrar el motivo.

### FR-004 Punto de recuperación por VM

La unidad de copia y restauración es la **VM**. Los discos seleccionados se capturan en el mismo job de libvirt y
comparten el mismo instante. Cada punto se identifica por el ID de snapshot de Restic y un UUID de ejecución.

### FR-005 Consolidación

Cada punto de recuperación es un único snapshot de Restic con todas las regiones y los metadatos: equivale a un FULL
sintético, aunque solo se hayan leído los cambios. Borrar cualquier otro snapshot no debe afectarle.

Consolidar es, por tanto, eliminar puntos intermedios según la política de cada VM (últimos N, por hora, diarios,
semanales, mensuales, anuales) y liberar el espacio que solo usaban ellos. No lee la VM ni modifica checkpoints. Se puede
ejecutar en otra máquina cuando el repositorio es de solo añadir.

### FR-006 Definición de la VM

Guardar en el mismo snapshot el XML del dominio, la NVRAM de UEFI y el estado del TPM emulado cuando existan. Pueden
contener secretos: solo se escriben en el repositorio cifrado.

### FR-007 Almacenamiento local o remoto

El repositorio primario puede ser local o remoto, con cualquier backend de Restic. La copia debe poder cerrar el job de
libvirt antes de terminar una subida lenta (ver staging en `BACKUP_DESIGN.md`).

En [rotación](docs/adr/0017-rotacion.md) hay un solo medio conectado cada vez. Cada repositorio local autorizado
mantiene sus incrementales y se puede restaurar por separado. El cambio de medio no requiere una copia local
permanente. Si falta el montaje o el ID no está autorizado, la copia debe fallar antes de iniciar la captura.

### FR-008 Replicación

Copiar los snapshots confirmados a repositorios secundarios, de forma asíncrona y con estado independiente del primario.

### FR-009 Restauración

Reconstruir uno, varios o todos los discos de un punto como raw o qcow2 y recuperar su definición. No sobrescribir un
disco existente ni redefinir un dominio sin una opción explícita.

### FR-010 Navegación por archivos

Mostrar la estructura de archivos del invitado tal como estaba en cualquier punto, y permitir copiar archivos y
directorios sueltos. Siempre en solo lectura, sin restaurar el disco entero ni arrancar la VM original. Debe poder abrir
varios puntos a la vez para compararlos.

### FR-011 Estado

Mostrar, a partir del repositorio, la última copia válida de cada VM, su antigüedad y las copias incompletas, en texto y
en JSON para la monitorización. Permitir consultar la consistencia, los discos y las omisiones de un punto.
Avisar de las VM locales sin configurar cuando se haya definido una lista de VM.

### FR-012 Verificación

Comprobar cada snapshot antes de confirmarlo, ejecutar `restic check` según política y ofrecer una prueba de
restauración de extremo a extremo.

### FR-013 VM apagadas

Copiar también VM apagadas, si se pide. libvirt rechaza el backup de un dominio inactivo, así que virtkeep las arranca en
pausa y las apaga al terminar (ver `BACKUP_DESIGN.md`).

## 5. Requisitos no funcionales

- No confirmar un backup hasta que el snapshot esté completo y verificado en el primario.
- Un fallo en cualquier punto no pierde el registro de bloques modificados.
- Operaciones recuperables tras matar el proceso o reiniciar el hipervisor.
- Bloqueo por VM: libvirt solo admite un job de backup a la vez en cada dominio.
- Límite configurable de VM simultáneas, de FULL simultáneos y de ancho de banda.
- Espacio de scratch y staging comprobado antes de empezar y vigilado durante la copia.
- Logs estructurados con el UUID de ejecución y sin secretos.
- Contraseñas de Restic mediante fichero o comando, nunca en argumentos.
- La indisponibilidad de un secundario permite seguir haciendo copias en el primario. La consolidación exige
  consultar los secundarios que protegen copias pendientes. La protección está activa por defecto.
- Perder el disco del sistema del hipervisor no impide listar, navegar ni restaurar las copias.
- Código de salida distinto de cero si alguna VM no se ha copiado.

## 6. Consistencia

- `crash-consistent`: estado de los discos sin coordinación con el invitado.
- `filesystem-consistent`: freeze y thaw mediante QEMU Guest Agent.
- `powered-off`: la VM estaba apagada.

El punto registra el nivel **obtenido**. Con `freeze: try` se pueden espaciar los intentos con `freeze_every`
y continuar como `crash-consistent` si falla la congelación. Con `freeze: require` cada copia de una VM en ejecución
requiere que la congelación tenga éxito. No usar la etiqueta `application-consistent`.

## 7. Criterios de aceptación

1. Un FULL restaurado es idéntico, byte a byte, al estado del disco en el instante de la captura.
2. Lo mismo tras 30 incrementales con escrituras durante cada captura.
3. Tras borrar todos los snapshots menos uno y ejecutar `prune`, ese punto se restaura intacto.
4. Matar virtkeep, Restic o libvirt en cada paso del flujo no corrompe puntos anteriores ni pierde cambios en el
   siguiente incremental.
5. Un incremental sin cambios lee cero regiones de disco.
6. Con el repositorio remoto caído, la copia falla de forma limpia y la siguiente recoge todos los cambios.
7. Una VM con dos discos y UEFI se restaura en un hipervisor limpio y arranca.
8. Se navega por los archivos de dos copias de fechas distintas a la vez y se recupera un archivo suelto, sin arrancar
   la VM ni restaurar el disco.
9. El binario es estático y funciona en un hipervisor sin Python ni librerías de desarrollo.
10. Tras consolidar una serie de incrementales, los puntos conservados se restauran intactos y el siguiente backup sigue
    siendo incremental.
