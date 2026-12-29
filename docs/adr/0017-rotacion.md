# ADR 17. Incrementales independientes para repositorios rotatorios

- **Estado** aceptado
- **Fecha** 2026-12-29

## Contexto

Solo hay un disco de copia conectado cada vez. El hipervisor dispone de espacio para el scratch de QEMU,
pero puede carecer de espacio para otra copia completa. Al cambiar de disco, el último checkpoint de
la VM suele corresponder a un snapshot del disco ausente.

## Decisión

Cada miembro de la rotación es un repositorio Restic inicializado por separado. Su ID completo identifica
la serie. Los checkpoints de esa serie se llaman `virtkeep-rot-<id del repositorio>-<uuid de ejecución>`.
El manifiesto ya guarda ese nombre. El formato del snapshot y la etiqueta `run` se mantienen.

Todos los checkpoints siguen en una sola cadena de libvirt. Se comprueba su parentesco antes de filtrar
por repositorio. Para continuar desde un antecesor, se pide a libvirt el incremental desde su nombre y a
Restic el padre de esa misma ejecución en el disco presente. Si la continuidad es dudosa se hace un FULL.

Mientras haya una rotación, se difiere la limpieza hasta verificar el nuevo punto. Solo se retiran los
checkpoints de la serie sustituida o de un repositorio retirado expresamente. Se usa el borrado normal
de libvirt incluso para los intermedios. Así los cambios llegan al padre aunque sea de un disco ausente.
Si falla la fusión se detiene la limpieza. El borrado de solo metadatos podría perder esos cambios.

Tras una caída de QEMU puede faltar un bitmap. En el laboratorio, al intentar borrar su checkpoint,
libvirt cambió el padre de los hijos antes de devolver un error y la cadena quedó dividida. Por eso,
si el incremental recién terminado no ha probado el checkpoint que se quiere retirar, se consulta
su [XML con estimaciones de tamaño](https://libvirt.org/formatcheckpoint.html). Si falta la estimación
de algún bitmap y el checkpoint tiene padre, se aplaza la fusión. Un tamaño cero sí es válido.
Solo en la raíz, sin un padre al que transferir cambios, se permite descartar los metadatos tras
verificar la copia de sustitución.

## Consecuencias

- Cada USB conserva sus propios instantes de recuperación. Al volver recibe el estado actual con los
  cambios acumulados. Los instantes de otros USB no se replican.
- En condiciones normales queda un checkpoint por VM y repositorio con incrementales. Puede haber más
  tras una interrupción. Los discos de lectura completa siguen requiriendo la misma lectura.
- El modo clásico conserva su nombre y su serie. La primera copia en rotación hace un FULL por medio y
  conserva los checkpoints clásicos. Esta versión protege los de la rotación también en modo clásico.
  No se deben ejecutar binarios anteriores para copiar la misma VM porque podrían retirar los de otros medios.
- No se añade estado local. Para restaurar basta el repositorio elegido y sus credenciales.
