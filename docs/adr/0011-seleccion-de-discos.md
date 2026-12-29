# ADR 11. Selección de discos por VM

- **Estado:** aceptado
- **Fecha:** 2026-12-29

## Contexto

Con `exclude`, un disco nuevo entra en la copia salvo que se haya excluido expresamente. Algunas VM necesitan
limitar la copia a determinados discos incluso cuando cambia su configuración en libvirt.

## Decisión

Cada VM puede indicar una lista `include` de destinos de libvirt. Si se omite, se consideran todos los discos.
Después se aplica `exclude`, que tiene prioridad. Se conserva el orden de la definición del dominio.

Se rechazan las listas con nombres vacíos, repetidos o rutas, y un `include` vacío o sin valor. Si un disco
solicitado y no excluido falta o no es apto para la captura, la copia falla antes de crear el checkpoint.
Un destino excluido puede estar ausente. La selección final debe contener al menos un disco.

## Consecuencias

Una configuración previa con destinos válidos en `exclude` sigue teniendo el mismo efecto. Las versiones anteriores
rechazan la clave `include`. El formato de los snapshots se conserva. El manifiesto registra los discos copiados
y las omisiones. La restauración retira los dispositivos omitidos de la definición adaptada.

La continuidad se comprueba con los discos del manifiesto. Si cambian se hace un FULL. Dos reglas que seleccionan
los mismos discos permiten continuar con incrementales.
