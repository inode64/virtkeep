# ADR 24. Rechazar opciones de restauración vacías

Aceptado el 31 de diciembre de 2026.

## Contexto

Si un cliente MCP enviaba `"disks": []` o `"disks": null`, el servidor llamaba a `restore` sin opciones
`-disk` y recuperaba toda la máquina. Tanto `"format": ""` como `-format ""` seleccionaban el formato
predeterminado. Por ejemplo, un script que recibía el formato de una variable vacía podía escribir un disco raw
en un fichero llamado `vda.qcow2`.

## Decisión

Rechazar una lista de discos vacía o nula al leer el JSON de MCP. Una vez decodificado el campo,
una lista nula y la omisión de la lista tendrían la misma representación en Go.
Rechazar un formato vacío en ambas interfaces, incluso si se había indicado otro formato previamente.
Estas entradas fallan antes de consultar el repositorio o crear el destino.

## Consecuencias

Los clientes que quieran recuperar la máquina entera deben omitir `disks`. Para recuperar solo discos,
deben indicar uno o varios nombres. Al omitir el formato se conserva el valor predeterminado de qcow2
para una máquina y raw para los discos seleccionados. Las copias existentes se leen igual que antes.
