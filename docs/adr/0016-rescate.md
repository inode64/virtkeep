# ADR 16. Selección segura y rescate explícito de copias incompletas

Aceptado el 29 de diciembre de 2026.

## Contexto

Una copia interrumpida puede conservar un disco entero. Recuperarla por defecto expone al operador a
datos incompletos. El recuento del catálogo tampoco detecta una región truncada, y leer todo el
contenido antes de un montaje impediría el acceso bajo demanda.

## Decisión

Por nombre, UUID o fecha se elige el último punto completo del intervalo. Se avisa de los puntos más
recientes descartados. Por ID se exige una coincidencia única de al menos ocho caracteres. Se fija el
ID completo antes de continuar, como en el [ADR 15](0015-seleccion-temporal.md).

Antes de montar o restaurar se contrasta el listado con el manifiesto y la identidad de la ejecución.
Si falla esta comprobación, se detiene la operación. Para diagnosticar o rescatar una copia incompleta
se exige el ID y la opción explícita `-allow-incomplete`. Se mantienen los requisitos de identidad,
rutas y regiones inequívocas. El montaje de solo lectura devuelve errores de E/S en las regiones
perdidas o truncadas. La restauración solo acepta discos explícitos íntegros a nivel estructural.
Quedan excluidas la restauración de la VM entera y su definición en libvirt.

## Consecuencias

Se añade una lectura de metadatos antes de recuperar. Para verificar también los datos se mantiene
`verify -snapshot ID -restore` para las copias completas. Se conservan el formato del repositorio y las
reglas de elección del padre y de replicación. Las copias parciales pueden conservarse temporalmente con
`keep_incomplete` sin desplazar a ninguna copia completa. La duración predeterminada es cero.
