# ADR 18. Rechazar una selección de máquinas nula

- **Estado** aceptado
- **Fecha** 2026-12-29

## Contexto

Si se comentan todas las entradas bajo `machines:`, YAML asigna un valor nulo a la clave.
El lector lo convertía en la misma lista vacía que usa el mantenimiento de todos los equipos.
En una reproducción con un repositorio simulado, `consolidate` sin argumentos pidió eliminar
un snapshot de otro hipervisor. También desaparecían las entradas nulas dentro de una lista.

## Decisión

Validar la selección original antes de consultar el repositorio. Rechazar el valor nulo de
`machines` y cualquier elemento nulo. Omitir la clave o escribir `machines: []` mantiene
la selección de todas las VM para el mantenimiento sin argumentos.

## Consecuencias

Los ficheros que dejaban solo comentarios bajo la clave deben indicar qué VM se quieren mantener
o quitar también la clave. Esta regla complementa la [selección explícita](0012-seleccion-explicita.md).
El formato de las copias existentes y la selección por nombre se conservan.
