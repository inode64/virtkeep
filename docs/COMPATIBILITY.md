# Compatibilidad

## Versiones probadas

Las pruebas de integración pasan con estas dos combinaciones, comprobadas el 2026-12-24:

| Componente | Mínima | Actual |
| --- | --- | --- |
| libvirt | 7.6.0 | 12.6.0 |
| QEMU | 6.1.0 | 10.2.3 |
| Restic | 0.17.1 | 0.20.0 |
| fusermount3 | 3.10.5 | 3.18.3 |
| rest-server | 0.15.0 | 0.15.0 |

En las dos: `virtqemud` con `qemu:///session`, y con `qemu:///system` como root y QEMU en otro usuario; Linux 7.3.10,
x86-64; y Alpine Linux 3.25.1 con UEFI como invitado. La mínima se probó con los paquetes de Fedora 35, pero con
ese mismo núcleo.

Las versiones de Go y de las librerías están en `go.mod`.

El 2026-12-28 se probó a mano, con la combinación actual, un Windows Server 2019 real con UEFI, el agente de QEMU, un
disco qcow2 de 50 GiB en CephFS y el repositorio en NFS. El FULL tardó un minuto y el incremental siguiente, 6 segundos.
En las dos copias el agente congeló los tres sistemas de ficheros durante 1,2 segundos. La VM se restauró en otro
hipervisor, sin red, y arrancó. Allí se copió otra vez, en marcha y apagada, y el disco de la última copia, restaurado,
fue idéntico byte a byte al suyo.

El 2026-12-29 se probó a mano el agente de QEMU en Linux con dos discos qcow2 y el repositorio en NFS. En el FULL
y los tres incrementales congeló los tres sistemas de ficheros entre 38 y 56 ms. Las cuatro copias quedaron como
`filesystem-consistent`. Tras conservar solo la última, `verify -read 1/1` comprobó todos los datos del repositorio.
Con `browse -raw` se recuperó un archivo de una partición ext4 en una VM auxiliar aislada, en modo de solo lectura.

El 2026-12-29 se probó la [rotación](../README.es.md#discos-usb-rotatorios) con las dos combinaciones sobre
Linux 7.3.11. Se alternaron cinco repositorios Restic en una misma ruta. Tras cada una de las trece copias
se restauraron y compararon los dos discos de la VM. También se comprobó la recuperación de dos series
tras terminar QEMU con `SIGKILL`. Se usaron directorios en tmpfs y montajes de enlace en el laboratorio
de sistema. Queda por probar la extracción física de un USB durante una copia.

En Debian 13 con perfiles dinámicos de AppArmor se comprobó que el diagnóstico de `doctor` coincidía con el
resultado de la copia con y sin la regla del socket. Al cambiar `backup.directory` se repitió la prueba antes
y después de adaptar la regla, sin reiniciar la VM.

Quedan por comprobar el demonio único `libvirtd`, núcleos antiguos, SELinux, discos con más de una
imagen base y otras arquitecturas.

## Mínimos

| Componente | Mínimo | Motivo |
| --- | --- | --- |
| libvirt | 7.6.0 | Primera versión con copias incrementales mediante `virDomainBackupBegin` |
| QEMU | 6.1 | La que exige libvirt 7.6.0 para esa función |
| Restic | 0.17.1 | La 0.17.0 falla a veces con `circuit breaker open` si otro proceso usa el mismo repositorio |

## Discos

| Tipo | Estado |
| --- | --- |
| qcow2 (`compat=1.1`) | FULL e incrementales |
| raw, dispositivos de bloques como LVM y qcow2 antiguos (`compat=0.10`) | Se leen enteros en cada copia |
| `lun`, `vhostuser` y `shareable` | La copia falla, salvo que la configuración excluya el disco |
| CD-ROM, disquete, discos de solo lectura y excluidos | No se copian; consta en el manifiesto |
| Dispositivos SCSI (`hostdev`) y directorios (`filesystem`) del anfitrión | Igual que los anteriores |
| Memoria en un fichero (`nvdimm`) y `pstore` | Igual que los anteriores |
| Núcleo, `initrd` y `dtb` de un arranque directo, y secreto que cifra el TPM | Igual que los anteriores |

## Comportamiento comprobado de libvirt y QEMU

| Situación | Resultado |
| --- | --- |
| `DomainAbortJob` durante una copia | Cierra el job, borra el scratch y conserva el checkpoint nuevo |
| Borrar el checkpoint nuevo | Sus cambios pasan al anterior |
| `TRIM` del invitado | Marca el rango como modificado; se lee como cero |
| Apagado ordenado | Conserva el bitmap |
| `SIGKILL` a QEMU | Se pierde el bitmap; solo se puede borrar el checkpoint con «solo metadatos» |
| Reiniciar `virtqemud` con una copia en curso | El job y el export NBD siguen activos |
| Segunda copia simultánea del mismo dominio | Espera unos 30 segundos y falla |
| Cerrar un job cuando hay otro esperando | El siguiente empieza enseguida; con libvirt 7.6, en menos de 20 ms |
| Scratch lleno | Falla la escritura del invitado; la copia sigue siendo coherente |
| Dominio apagado | No admite copias; arrancado en pausa, sí |
| Cambiar el tamaño de un disco con checkpoints | Permitido; virtkeep hace un FULL |
| Checkpoint con un disco raw o qcow2 antiguo | Lo rechaza; una copia sin checkpoint, no |
| Incremental desde un checkpoint que no incluye un disco | Error 109, salvo con `backupmode='full'` en ese disco |
| Fallo al borrar un checkpoint | El siguiente se queda sin padre, y la lista pierde el orden |

## Otras herramientas de copia

virtkeep solo mira y borra sus checkpoints, que empiezan por `virtkeep-`. Al revés no siempre es así: virtnbdbackup 2.55
se niega a hacer copias completas, incrementales y diferenciales de una VM que tenga checkpoints ajenos (visto en su
código, sin probar). Las dos no pueden copiar a la vez la misma VM: para volver a virtnbdbackup hay que borrar antes los
de virtkeep con `virsh checkpoint-delete`, sin `--metadata`. Los de virtnbdbackup conservan entonces todos sus cambios,
también los que se escribieron entre las copias de virtkeep.
