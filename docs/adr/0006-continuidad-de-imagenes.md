# ADR 6. Identificar las imágenes antes de continuar un incremental

- **Estado:** aceptado
- **Fecha:** 2026-12-24

## Contexto

Una imagen qcow2 puede sustituirse por otra del mismo tamaño que conserve la ruta y el bitmap. En el laboratorio,
un bloque diferente de la imagen nueva marcado como limpio se restauró con el contenido de la antigua.

## Decisión

Para cada disco con bitmap se guarda una etiqueta de Restic `image-<destino>` con la huella SHA-256 de la cadena
de imágenes que describe libvirt. De cada fichero se incluyen la ruta, el formato, el dispositivo, el inodo y la
fecha de creación que devuelve Linux mediante `statx`. El tamaño físico y la fecha de modificación cambian al escribir.

Si falta la etiqueta, cambia la huella o algún eslabón no se puede identificar, se hace un FULL. Se vuelve a
comprobar la identidad tras esperar turno. El checkpoint anterior se conserva hasta que se verifica el nuevo FULL
por cambio de imagen. Los discos que siempre se leen enteros pueden seguir junto a los incrementales.

## Consecuencias

Se conserva el manifiesto de versión 1. Los snapshots antiguos se pueden restaurar y la primera copia tras
actualizar será un FULL. Se usa directamente `golang.org/x/sys/unix` (BSD de tres cláusulas), ya presente en el
módulo, porque la biblioteca estándar no expone la fecha de creación de Linux.

Una imagen sin fecha de creación, con datos externos, con segmentos o sin fichero local identificable obliga a
leer toda la VM en cada copia. Las escrituras fuera de QEMU sobre el mismo inodo pueden pasar inadvertidas.
Conviene programar el contraste periódico y evitar que cambien las imágenes por fuera de libvirt mientras se usan.
