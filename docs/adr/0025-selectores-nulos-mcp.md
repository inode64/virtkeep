# ADR 25. Rechazar selectores nulos de repositorio y máquinas en MCP

Aceptado el 31 de diciembre de 2026.

## Contexto

El esquema que el SDK deduce de los tipos de Go admitía `null` en `secondary` y `machines`. Al leer una
petición, ese valor quedaba indistinguible de un campo omitido. Una consolidación confirmada con
`"secondary": null` podía borrar copias del principal. Con `"machines": null` podía aplicar la retención
a todas las VM del repositorio si no había una selección configurada.

## Decisión

Exigir en el esquema de entrada que `secondary` sea una cadena y `machines` una lista cuando estén presentes.
El servidor publica el mismo esquema que valida antes de ejecutar cada consulta, vista previa o acción.
Así se rechaza el valor nulo antes de consultar el repositorio, incluso con `confirm` activado.

## Consecuencias

Los clientes deben omitir `secondary` para usar el principal e indicar un nombre de secundario para cambiar
de destino. Omitir `machines` o enviar `[]` conserva la selección predeterminada de cada herramienta.
Esta decisión extiende a MCP las reglas de [selección explícita](0012-seleccion-explicita.md) y
[selección de máquinas](0018-seleccion-nula.md). El contenido de las copias se conserva.
