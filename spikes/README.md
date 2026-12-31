# Prototipo

El prototipo `regionfs` reproduce las pruebas de regiones del
[apartado 4 del diseño de Restic](../RESTIC_DESIGN.md#4-evidencia). Es un módulo Go independiente
que se ejecuta sin root y queda fuera de la distribución. Se retirará cuando la suite de integración
cubra la prueba de escala.

Necesitas Bash, la versión de Go de [go.mod](regionfs/go.mod), `restic`, `jq`, `fusermount3`
y acceso a `/dev/fuse`. Ejecuta desde la raíz del repositorio y deja unos 2 GB libres en
`$TMPDIR` (por defecto, `/tmp`) para la prueba de escala.

```sh
./spikes/regionfs/run.sh
./spikes/regionfs/run.sh escala
```

La primera prueba lee 3 de 64 regiones en el incremental. Las demás devuelven `EIO` si se leen.
Al repetir sin padre, se espera el código 3 de Restic y un snapshot incompleto. Tras borrar las otras
copias, la prueba restaura el incremental, compara el disco byte a byte y ejecuta `restic check`.

La prueba de escala lee 1.024 de 262.144 regiones. Usa ficheros de 2 KiB para reproducir con
512 MiB de datos el número de regiones de un disco de 1 TiB dividido en bloques de 4 MiB.
Ambas pruebas borran su directorio temporal al salir e imprimen `CORRECTO` si pasan.
