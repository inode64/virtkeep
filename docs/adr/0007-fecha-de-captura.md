# ADR 7. Mantener el orden de los puntos de recuperación si retrocede el reloj

- **Estado:** aceptado
- **Fecha:** 2026-12-24

## Contexto

El catálogo elige la última copia y calcula la retención por la hora del snapshot. Restic reutiliza las regiones
según las fechas de sus ficheros. Si solo se adelantan estas últimas, un incremental puede ordenarse antes que
su padre y ser el único punto que borre una retención de una copia.

## Decisión

Al iniciar la captura se calcula una sola fecha para el manifiesto, los ficheros modificados y la petición a
Restic, también cuando se sube directamente. Se toma como límite inferior la mayor fecha del padre, incluyendo
la del propio snapshot. Si el reloj no ha pasado ese límite, se usa el siguiente segundo entero.
La hora de la última lectura completa se sigue midiendo con el reloj real.

También se conserva como límite inferior la fecha del último snapshot completo de la VM que el catálogo
considera fiable. Este límite sigue vigente aunque cambie el tamaño de región, no haya un checkpoint utilizable
o falle el intento incremental y se repita la captura como FULL.

El catálogo considera antiguas las fechas que superan en más de una hora el reloj local y la replicación las omite.
Si el padre supera ese margen se hace un FULL con la hora actual, conservando el checkpoint hasta confirmarlo.

Para elegir el padre de un incremental se usa la cadena de checkpoints de libvirt. La fecha de creación
puede retroceder y el borrado fallido de un checkpoint puede romper la cadena. Si falta un vínculo se hace un FULL.

## Consecuencias

Se mantiene el formato existente. Los puntos anteriores no se reescriben. Durante el ajuste, la fecha mostrada
puede quedar por delante del reloj local. Las capturas usan la precisión de segundos de la opción `--time` de Restic.
