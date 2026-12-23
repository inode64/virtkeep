# ADR 3. Sin base de datos ni estado local

- **Estado:** aceptado
- **Fecha:** 2026-12-23

## Contexto

Hay que saber qué checkpoint corresponde a qué snapshot, y si este es válido, también después de un corte en cualquier
momento. Una base de datos local sería una tercera fuente que puede contradecir a libvirt y al repositorio, y que se
pierde con el hipervisor.

## Decisión

Cada ejecución tiene un UUID que figura en el nombre del checkpoint (`virtkeep-<uuid>`) y en la etiqueta `run` del
snapshot. La etiqueta `files` indica cuántos ficheros debe contener. Con eso se decide al empezar desde qué punto se
continúa, sin guardar nada más. Un `flock` por VM impide dos ejecuciones a la vez.

## Consecuencias

- La recuperación tras un corte es el camino normal, no uno aparte.
- Cada incremental abre el repositorio cuatro veces, y cada apertura cuesta en torno a medio segundo de CPU por la
  derivación de la clave de Restic.
- Sin repositorio no se puede empezar una copia, pero tampoco se toca ningún checkpoint.
- Si se borra a mano el último snapshot de una VM, la copia siguiente es un FULL.
