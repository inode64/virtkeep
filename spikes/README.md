# Prototipos

Código desechable que respalda la evidencia de `RESTIC_DESIGN.md`, apartado 4. No forma parte de virtkeep: cada
directorio es un módulo Go independiente y no se distribuye.

| Prototipo | Qué demuestra |
| --- | --- |
| `regionfs` | Restic reutiliza las regiones que devuelven `EIO`, y cómo se detecta un snapshot incompleto |
| `nbd` | go-nbd lee la asignación y los dirty bitmaps de QEMU |
| `browse` | Se leen archivos de dos copias sin restaurar el disco |

Cada uno se ejecuta con su `run.sh`, sin root. Trabajan en un directorio temporal que borran al terminar y devuelven un
código distinto de cero si algo no cuadra.

```sh
./regionfs/run.sh          # unos segundos
./regionfs/run.sh escala   # 262.144 ficheros; medio minuto y unos 2 GB en $TMPDIR
./nbd/run.sh
./browse/run.sh
```

Necesitan Go, `restic`, `jq`, `fusermount3`, las herramientas de QEMU (`qemu-img`, `qemu-io`, `qemu-nbd`) y e2fsprogs
(`mke2fs`, `debugfs`).

Cuando la Fase 0 tenga pruebas de integración equivalentes, este directorio se elimina.
