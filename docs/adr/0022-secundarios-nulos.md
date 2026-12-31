# ADR 22. Rechazar un mapa nulo de repositorios secundarios

- **Estado** aceptado
- **Fecha** 2026-12-31

## Contexto

Al comentar todos los destinos bajo `secondaries:`, YAML asigna un valor nulo a la clave.
El lector lo trataba como una lista de destinos vacía. Con dos copias completas, `last: 1` y un
secundario vacío, `consolidate -dry-run` pasaba a proponer el borrado de la copia más antigua
aunque todavía estuviera pendiente de replicación.

## Decisión

Rechazar el valor nulo de `secondaries` al cargar la configuración, antes de abrir el repositorio.
Para trabajar sin secundarios se puede omitir la clave o escribir `secondaries: {}`.

## Consecuencias

Los ficheros que dejaban solo comentarios bajo la clave necesitan indicar la selección de forma explícita
o retirar la clave. Los destinos configurados siguen protegiendo las copias pendientes por defecto.
Para omitir la protección de un destino concreto se mantiene `protect_pending: false`.
