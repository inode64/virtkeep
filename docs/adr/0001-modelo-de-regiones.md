# ADR 1. Guardar cada disco como un árbol de regiones

- **Estado:** aceptado
- **Fecha:** 2026-12-23

## Contexto

Hacen falta incrementales sin fin, y poder borrar cualquier copia intermedia sin volver a leer la VM. Las alternativas
son un formato propio de deltas o packs, que obliga a escribir también la consolidación, la recolección y la
verificación, o entregar a Restic una imagen completa, que obliga a leerla entera en cada copia.

## Decisión

Cada disco se presenta a Restic, mediante FUSE, como un árbol de ficheros de tamaño fijo. Restic reutiliza del snapshot
padre los que conservan ruta, tamaño y fecha, sin abrirlos. Solo se leen las regiones que el bitmap marca.

Las regiones sin cambios devuelven siempre `EIO`. Si Restic no usara el snapshot padre, la copia fallaría en vez de
guardar ceros.

## Consecuencias

- Todos los snapshots son completos. Consolidar es borrar snapshots.
- No hay formato propio que mantener: con Restic y el manifiesto basta para reconstruir un disco.
- Un cambio de un solo bloque obliga a leer y guardar una región completa, aunque Restic deduplica el resto.
- El número de ficheros crece con el disco: 262.144 por TiB con regiones de 4 MiB.
- Dependemos de que Restic mantenga su regla para detectar cambios. Lo vigilan la verificación de cada copia y
  `TestIgnoredParentForcesFull`.
