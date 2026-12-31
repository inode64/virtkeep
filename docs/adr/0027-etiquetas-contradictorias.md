# ADR 27. Descartar los valores contradictorios de una etiqueta

Aceptado el 31 de diciembre de 2026.

## Contexto

Restic admite varias etiquetas con la misma clave. En un snapshot de tres archivos, leer solo la primera
de las etiquetas `files=4` y `files=3` permitía borrar la copia como parcial. Al invertir el orden,
esa misma copia se consideraba completa y podía desplazar a la última fiable. El filtro por `vm` de
Restic también devuelve snapshots que llevan otro UUID además del solicitado.

## Decisión

Usar el valor de una clave solo si todas sus apariciones coinciden. Dos valores distintos equivalen a
carecer de esa etiqueta. Se admite la repetición de un valor idéntico.

- Un recuento `files` contradictorio impide asegurar que la copia está completa o que faltan archivos.
  Su resultado es `unknown` y la consolidación la conserva.
- Sin un único `vm` y un único `run` se excluye el punto del historial de cada VM. También se comprueba
  el UUID al buscar el padre de un incremental, aunque Restic ya haya filtrado por la etiqueta.
- Si falla la identificación de una imagen por `image-<disco>`, se hace un FULL. Si falla solo `name`,
  el catálogo muestra el UUID de la VM.

## Consecuencias

No cambia el formato de las copias. Un punto ambiguo puede dejar de aparecer como la última copia
utilizable. La selección de un padre sigue las reglas de [continuidad](0006-continuidad-de-imagenes.md).
El diagnóstico y el [rescate por ID](0016-rescate.md) siguen exigiendo identificar la VM y la ejecución.
