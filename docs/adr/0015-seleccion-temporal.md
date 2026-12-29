# ADR 15. Recuperar por fecha o última copia

Aceptado el 29 de diciembre de 2026.

## Contexto

Una recuperación lee varios objetos. Si se pidiera a Restic la última copia en cada lectura, una copia
nueva podría mezclar discos de distintos momentos o de distintas VM.

## Decisión

La CLI y MCP resuelven la selección temporal una sola vez en el catálogo del repositorio elegido.
Se busca el UUID de la VM en todo el historial y se rechazan los nombres ambiguos. Se elige el último
punto completo hasta el instante indicado, incluido. La operación usa su ID para todas las lecturas.

Una fecha sin hora incluye hasta el final de ese día local. Las horas relativas representan tiempo
transcurrido. Días y semanas conservan la hora local incluso si cambia el horario de verano.

## Consecuencias

Se mantiene la restauración por ID. Con una selección temporal el argumento identifica a la máquina.
Si una consolidación retira el punto antes de poder abrirlo, falla la lectura. No se cambia de punto.
