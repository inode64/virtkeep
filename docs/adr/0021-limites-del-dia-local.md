# ADR 21. Respetar los límites del día local al seleccionar copias

Aceptado el 31 de diciembre de 2026.

## Contexto

El [ADR 15](0015-seleccion-temporal.md) fija un límite inclusivo para la recuperación. Al adelantar
el reloj, Go puede desplazar una hora inexistente hasta después del salto. En Madrid, pedir las
02:30 del 29 de marzo de 2026 podía seleccionar una copia de las 03:15. En zonas que cambian de
hora a medianoche, sumar un día al inicio del anterior también podía incluir copias de otra fecha.

## Decisión

La CLI y MCP rechazan las horas locales inexistentes, también al retroceder días o semanas.
Una fecha sin hora abarca desde su primer instante hasta justo antes del comienzo del siguiente
día local. Si se repite la medianoche, cuenta desde la primera. Si la fecha completa se omitió
en esa zona, se rechaza la selección.

## Consecuencias

Los límites de `-from`, `-to` y `-at` se validan antes de consultar el catálogo. Para identificar
una de las dos apariciones de una hora repetida se puede indicar el desplazamiento UTC en formato
RFC 3339. Las horas relativas siguen contando tiempo transcurrido.
