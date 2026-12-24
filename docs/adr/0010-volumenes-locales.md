# ADR 10. Identidad de volúmenes locales de libvirt

- **Estado:** aceptado
- **Fecha:** 2026-12-24

## Contexto

Con `type="volume"` la definición puede dar únicamente los nombres del pool y del volumen. Esos nombres se
pueden reutilizar después de sustituir la imagen.

## Decisión

Se consulta el pool y el volumen en la conexión local de libvirt. Para volúmenes de tipo fichero se obtiene
la ruta absoluta mediante `StorageVolGetPath` y se aplica la comprobación de toda la cadena del
[ADR 6](0006-continuidad-de-imagenes.md). La resolución solo afecta a la inspección de la imagen. Se conserva
el XML original. Al restaurar se sigue generando un disco de tipo fichero en el destino elegido.

## Consecuencias

Se necesita permiso de consulta sobre el almacenamiento para poder reutilizar el padre. Si falta, la ruta
no es local o no se puede comprobar la identidad de toda la cadena, se realiza un FULL.
