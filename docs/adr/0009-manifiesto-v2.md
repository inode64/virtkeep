# ADR 9. Metadatos de captura en el manifiesto v2

- **Estado:** aceptado
- **Fecha:** 2026-12-24

## Contexto

Una copia frecuente puede prescindir de la congelación si el invitado ya se congeló hace poco.
La política debe sobrevivir a un reinicio sin guardar estado local. El lector de v1 rechaza campos desconocidos.

## Decisión

Escribimos la versión 2 y seguimos leyendo la versión 1. `last_frozen` guarda la hora real de la última captura
`filesystem-consistent` de la cadena. Los incrementales la heredan hasta la siguiente congelación confirmada.
Para un padre v1 con esa consistencia se usa su fecha de creación. Sin referencia, con una fecha futura o en un
FULL se vuelve a intentar. `freeze_every` afecta solo a `try`. `require` y `never` conservan su significado.

Cada disco indica en `regions_read` cuántas regiones distintas se leyeron de la VM. Cuenta también las que
resultaron estar llenas de ceros durante un contraste. Una región que Restic reutiliza del padre sin leerla
no cuenta. En las copias anteriores el dato se desconoce, por lo que `inspect` muestra un guion y omite la clave JSON.

## Consecuencias

Hay que actualizar los lectores y las herramientas de recuperación antes de empezar a escribir v2. Los binarios
anteriores rechazan esos manifiestos. Las copias existentes y la representación de las regiones se conservan.
