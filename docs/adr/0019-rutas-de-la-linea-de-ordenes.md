# ADR 19. Validar las rutas de la línea de órdenes antes de leer el YAML

- **Estado** aceptado
- **Fecha** 2026-12-29

## Contexto

virtkeep lee las opciones dos veces para que puedan sustituir los valores del fichero.
Una ruta absoluta en el YAML ocultaba una opción relativa durante la validación. Al volver
a aplicar la opción, el directorio desde el que se lanzaba virtkeep podía determinar
el socket de libvirt o el directorio del TPM.

## Decisión

Aplicar la misma validación de rutas a la primera lectura de las opciones y al fichero.
Las rutas relativas en `-socket`, `-tpm-directory` y `-directory` son errores de uso.
Una ruta vacía también lo es: al añadirle el UUID de la VM queda una ruta relativa al directorio
actual. En el fichero, una ruta vacía conserva la predeterminada, igual que una clave sin valor.

## Consecuencias

Los guiones que pasaban rutas relativas en esas opciones deben usar rutas absolutas.
Se mantiene la precedencia de la línea de órdenes. La ruta de `-config` y los destinos
de restauración conservan sus propias reglas.
