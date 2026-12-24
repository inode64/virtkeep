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

Sin comprobar: el demonio único `libvirtd`, núcleos antiguos, SELinux y AppArmor, invitados Windows, el agente invitado,
discos con cadena de backing files y otras arquitecturas.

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

virtkeep solo mira y borra sus checkpoints, que empiezan por `virtkeep-`. Al revés no siempre es así: virtnbdbackup 2.53
se niega a copiar una VM que tenga checkpoints ajenos, salvo con `--level copy` (visto en su código, sin probar). Las
dos no pueden copiar a la vez la misma VM: para volver a virtnbdbackup hay que borrar antes los de virtkeep con
`virsh checkpoint-delete`.
