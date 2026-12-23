# Prototipos

Código desechable que respalda la evidencia de `RESTIC_DESIGN.md`, apartado 4. No forma parte de virtkeep: cada
directorio es un módulo Go independiente y no se distribuye.

| Prototipo | Qué demuestra |
| --- | --- |
| `regionfs` | Restic reutiliza las regiones que devuelven `EIO`, y cómo se detecta un snapshot incompleto |
| `browse` | Se leen archivos de dos copias sin restaurar el disco |

Cada uno se ejecuta con su `run.sh`, sin root. Trabajan en un directorio temporal que borran al terminar y devuelven un
código distinto de cero si algo no cuadra.

```sh
./regionfs/run.sh          # unos segundos
./regionfs/run.sh escala   # 262.144 ficheros; medio minuto y unos 2 GB en $TMPDIR
./browse/run.sh
```

Necesitan Go, `restic`, `jq`, `fusermount3` y e2fsprogs (`mke2fs`, `debugfs`).

El prototipo de NBD se eliminó al quedar cubierto por `internal/integration`. Los demás se eliminarán cuando lo estén la
prueba de escala y la navegación por archivos.
