# ADR 12. Validación de la selección explícita

- **Estado:** aceptado
- **Fecha:** 2026-12-29

## Contexto

En un script, una variable vacía en `-config "$fichero"` o `-secondary "$destino"` podía dirigir la consolidación
al fichero predeterminado o al repositorio principal. En el YAML, `exclude: ["vda,vdb"]` dejaba ambos discos
en la copia porque la lista contenía un solo nombre que no coincidía con ninguno.

## Decisión

Solo la ausencia de la opción permite elegir el fichero predeterminado o el repositorio principal.
Si se pasa una de las dos opciones sin valor, la orden termina con código 2 antes de leer la configuración.

Cada elemento de `include` y `exclude` admite letras ASCII, cifras y guion bajo, con el prefijo opcional `ioemu:`.
La validación de caracteres evita interpretar una lista mal escrita como un único destino. Libvirt sigue
determinando los nombres de los discos presentes. Un disco excluido puede estar ausente, como establece
el [ADR 11](0011-seleccion-de-discos.md).

## Consecuencias

Los scripts que usaban valores vacíos para elegir los valores predeterminados deben omitir esas opciones.
Los nombres de disco van en elementos separados, por ejemplo `exclude: [vda, vdb]`.
Se conservan el formato y la lectura de las copias existentes.
