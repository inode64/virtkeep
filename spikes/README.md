# Prototipo

Código desechable que respalda la evidencia de `RESTIC_DESIGN.md`, apartado 4. No forma parte de virtkeep: es un módulo
Go independiente y no se distribuye.

`regionfs` demuestra que Restic reutiliza las regiones que devuelven `EIO`, y cómo se detecta un snapshot incompleto. Se
ejecuta sin root. Trabaja en un directorio temporal que borra al terminar y devuelve un código distinto de cero si algo
no cuadra.

```sh
./regionfs/run.sh          # unos segundos
./regionfs/run.sh escala   # 262.144 ficheros; medio minuto y unos 2 GB en $TMPDIR
```

Necesita Go, `restic`, `jq` y `fusermount3`. Se eliminará cuando `internal/integration` incluya la prueba de escala; los
prototipos de NBD y de navegación ya se eliminaron por eso.
