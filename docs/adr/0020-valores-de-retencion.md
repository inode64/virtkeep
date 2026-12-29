# ADR 20. Exigir un valor para cada regla de retención declarada

- **Estado** aceptado
- **Fecha** 2026-12-29

## Contexto

Una regla como `daily:` con la cantidad comentada se decodificaba como cero. Con `last: 1`
todavía activo, la consolidación podía borrar copias de días anteriores. En `keep_incomplete`
un valor nulo eliminaba el plazo de rescate de las copias parciales.

## Decisión

Validar los valores de la política general y de cada VM antes de abrir el repositorio.
Una regla con valor nulo invalida el fichero. El error identifica la regla y, cuando corresponde,
la VM.

## Consecuencias

Para desactivar una regla se puede omitir su clave o indicar cero de forma explícita, por ejemplo
`daily: 0` o `keep_incomplete: 0s`. La política vacía `retention: {}` de una VM sigue conservando
todas sus copias. Las copias existentes y el cálculo de las políticas válidas se mantienen.
