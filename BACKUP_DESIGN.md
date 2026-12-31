# Diseño de las copias continuas y los checkpoints

## 1. Conceptos

- **Checkpoint**: instante registrado por libvirt a partir del cual QEMU anota los bloques modificados en un bitmap
  persistente dentro del qcow2.
- **Checkpoint confirmado**: el asociado al último snapshot verificado. Normalmente hay uno por serie.
- **Región**: fragmento de tamaño fijo de un disco virtual; unidad de lectura y almacenamiento.
- **FULL**: se leen todas las regiones asignadas. **Incremental**: solo las que tienen bloques modificados. El snapshot
  resultante es completo en ambos casos.

### Copias continuas

```text
Lectura de la VM:   FULL ──► inc ──► inc ──► inc ──► inc ──► …
Snapshots:           S1       S2      S3      S4      S5         todos completos
Consolidación:       S1                       S4      S5         sin leer la VM
```

- Los incrementales continúan sin límite mientras se mantenga la continuidad del bitmap (apartado 5).
- La frecuencia la fija el programador del sistema. El bloqueo por VM impide que dos ejecuciones se solapen.
- Cada copia tiene un coste fijo aunque cambie poco: abrir el repositorio, recorrer los metadatos y guardar los nuevos.
  En el peor caso medido, 11 MB por TiB y copia, unos 1 GB al día con una copia cada 15 minutos. La consolidación lo
  recupera.
- El freeze del invitado también se repite en cada copia. Con intervalos cortos se puede reservar para algunas y dejar
  el resto como `crash-consistent`.

## 2. Ciclo del checkpoint

libvirt crea el checkpoint nuevo de forma atómica en la misma llamada que inicia el backup. No existe una operación de
«confirmar»: la confirmación consiste en decidir cuál de los dos se borra.

```text
Antes:      C1 (confirmado)
Captura:    C1 → C2          backup incremental desde C1, C2 creado en el mismo instante
Éxito:           C2          se borra C1
Fallo:      C1               se borra C2; sus cambios se fusionan con C1
```

Reglas:

- No crear el checkpoint en una llamada separada de `DomainBackupBegin`.
- No borrar C1 hasta que el snapshot esté verificado. Borrarlo es lo que confirma la copia.
- Al fallar, borrar C2 con la API normal, que fusiona sus cambios con C1. La opción de «solo metadatos» los pierde.
- Si libvirt rechaza la fusión de C2 con C1, se conservan ambos y se hace un FULL. Solo después de verificarlo se
  pueden borrar sus metadatos. Si el FULL falla o se interrumpe, el siguiente intento vuelve a encontrar C2.
  Un checkpoint anterior al padre confirmado sí se puede descartar porque sus cambios ya están en el snapshot.
- `DomainAbortJob` cierra el job y conserva C2, pero responde antes de que QEMU termine. Esperar a que
  `DomainBackupGetXMLDesc` diga que no hay job antes de tocar los checkpoints o empezar otra copia.
- No tocar los bitmaps con `qemu-img` ni con QMP.
- En el modo clásico los checkpoints se llaman `virtkeep-<uuid de ejecución>`. Reservar el prefijo
  `virtkeep-rot-` para la rotación y dejar intactos los checkpoints de otras herramientas.

### Rotación de repositorios

Con [rotación](docs/adr/0017-rotacion.md) el ciclo anterior se aplica por repositorio. Por ejemplo,
con A1 → B1, al volver A se inicia un incremental desde A1 y se crea A2 en la misma llamada.
Al verificar A2 se fusiona o retira A1 mediante el borrado normal de libvirt. Quedan B1 → A2.
Otra copia en A deja B1 → A3. Al borrar A2 sus cambios se fusionan con B1.

Para comprobar la continuidad se usa el parentesco de toda la cadena. Solo se buscan padres del
repositorio conectado, cuyo manifiesto debe identificar la VM, la ejecución y el checkpoint.
En una cadena compartida la limpieza del apartado 6 se difiere hasta verificar la copia nueva.
Un fallo de fusión detiene esa limpieza. Se conservan las referencias de los otros medios,
incluso si se omite la configuración de rotación en una ejecución posterior.

Tras un corte de energía puede hacer falta un FULL por medio. Al retirar un checkpoint intermedio
que no se usó como padre del incremental, se comprueba que libvirt pueda estimar el tamaño de cada
bitmap. Si falta alguna estimación, se difiere la retirada para proteger la cadena. Cuando ese
checkpoint se quede sin padre se podrán descartar sus metadatos tras verificar la copia.

## 3. Varios discos

Los discos seleccionados van en el mismo job, así que son del mismo instante. Se aplica `include` y después
`exclude` cada vez que se consulta la definición del dominio. El [ADR 11](docs/adr/0011-seleccion-de-discos.md)
explica qué ocurre si la selección cambia.

Solo un qcow2 de la versión 3 (`compat=1.1`) puede guardar el registro de bloques modificados. Los demás (raw, LVM, un
qcow2 antiguo) se leen enteros en cada copia, con `backupmode='full'` dentro del mismo job incremental, y no entran en el
checkpoint. Restic no vuelve a guardar lo que ya tenía, pero el coste de lectura y CPU es el de un FULL:

- La copia ocupa un turno de `parallel_full`, aunque los demás discos sean incrementales.
- El contraste periódico no los compara: no hay un registro que comprobar.
- Si ningún disco tiene registro, la VM no tiene checkpoints y todas sus copias son FULL.
- En los [volúmenes de libvirt](docs/adr/0010-volumenes-locales.md) se consulta la ruta del fichero en el pool.
- La versión de un qcow2 no está en la definición, así que se lee en la cabecera de la imagen.
- Si un disco pasa a tener registro, la copia siguiente es un FULL, porque el checkpoint no lo incluye. Si lo pierde, los
  demás siguen con incrementales. Tras verificar la copia se retira el checkpoint anterior. Si libvirt rechaza
  el borrado normal, se pueden descartar sus metadatos siempre que no haya una serie anterior que dependa
  de ellos. Los bitmaps de los otros discos pueden quedar en las imágenes.

La copia falla, salvo que se excluya el disco, cuando podría mezclar dos instantes. QEMU solo guarda el contenido antiguo
de lo que escribe él mismo, y libvirt no rechaza estos discos:

- `device='lun'`: la VM envía sus propias órdenes al dispositivo.
- `type='vhostuser'`: escribe otro programa.
- `<shareable/>`: pueden escribir otras VM.

Un disco que no se puede copiar nunca se omite sin más: dejaría una copia incompleta que parece completa.

## 4. Scratch y staging

Son dos espacios distintos:

| | Scratch | Staging |
| --- | --- | --- |
| Quién escribe | QEMU | virtkeep |
| Contenido | Datos antiguos de lo que el invitado sobrescribe durante la captura | Regiones modificadas ya leídas |
| Crece con | La duración del job y las escrituras del invitado | Los cambios desde la última copia |
| Obligatorio | Sí, en modo pull | No |

Con un repositorio remoto lento, leer bajo demanda alarga el job y hace crecer el scratch. El staging evita ese
problema: primero se copian las regiones a disco local, se cierra el job y después se sube.

El bitmap indica cuánto hay que leer **antes** de empezar, así que el modo por defecto (`auto`) decide así:

- Los directorios locales se leen bajo demanda. `statfs` permite tratar NFS, SMB/CIFS y FUSE como destinos remotos.
  SSHFS comparte identificador con otros montajes FUSE. Para leer bajo demanda en FUSE local, usa `never`.
- Si las regiones modificadas caben en el límite (`staging_limit`, 16 GiB) y en el espacio libre, se usa staging. No es
  libre el espacio que va a ocupar el staging de otra VM de la misma ejecución.
- Si no caben, como suele pasar en un FULL grande, se lee bajo demanda.

Con `always` la copia falla si no hay espacio, y con `never` siempre se lee bajo demanda.

- El fichero de staging se borra nada más abrirlo: desaparece con el proceso aunque lo maten, y no hay nada que limpiar.
- El job de libvirt se cierra al terminar de leer, y solo si su socket es el de virtkeep. Otro programa puede iniciar el
  suyo en ese instante, por ejemplo una migración, y `DomainAbortJob` lo cancelaría.
- La hora del snapshot es la del principio de la captura, no la de la subida.
- El checkpoint nuevo sigue sin confirmar hasta que el snapshot está verificado: si la subida falla, sus cambios se
  fusionan con el anterior, como siempre.

En ambos casos:

- Comprobar el espacio libre antes de empezar y vigilarlo durante la captura. Se mira cada 200 ms.
- Al llegar al umbral, abortar la copia: tiene prioridad que la VM siga funcionando. El job se cierra en ese momento,
  sin esperar a que Restic termine.
- El umbral debe ser positivo. `backup` y `doctor` rechazan `scratch_reserve: 0` en la sección `backup`. Quita esa
  clave para usar 1 GiB o indica otra cantidad. `-scratch-reserve` tiene prioridad sobre el fichero. Con el scratch
  lleno **falla la escritura del invitado** en cada bloque que necesite guardar su contenido antiguo. Al cerrar
  el job vuelve a escribir con normalidad.
- Limitar la duración de la copia (`-timeout`, 24 h). Si el servidor remoto desaparece, Restic no falla enseguida: en la
  prueba tardó 14 minutos. Mientras tanto el job sigue abierto y el scratch crece.
- El sistema de ficheros del scratch tiene que estar montado antes de arrancar la VM si el sistema no comparte los
  montajes, como puede pasar sin systemd. QEMU tiene su propio espacio de montajes y no vería uno posterior: la copia
  falla al empezar, sin consecuencias para la VM.

## 5. Cuándo hacer FULL

- No hay checkpoint confirmado o no existe en libvirt.
- El snapshot padre no está en el repositorio, o ha perdido datos: le faltan regiones, no tienen su tamaño, o Restic no
  puede leerlo o reutilizarlo aunque el repositorio responda.
- El bitmap falta o está marcado como inconsistente. libvirt responde con el error 109 al iniciar el backup.
- El servidor NBD no ofrece el contexto del bitmap.
- Ha cambiado el tamaño de un disco, su identidad o su cadena de backing files de un modo no validado.
- Falta la [huella de la cadena de imágenes](docs/adr/0006-continuidad-de-imagenes.md) o ha cambiado.
- La VM se ha restaurado o recreado.
- Ha cambiado el tamaño de región o el conjunto de discos que se copian.

`virtkeep backup -dry-run` aplica los mismos criterios de elección del padre y consulta la capacidad de los discos
en libvirt. Indica qué imagen ha cambiado o qué padre se podría usar, la capacidad total y el volumen de lectura
completa, el espacio libre del directorio de trabajo frente a `scratch_reserve`, así como los discos de lectura completa
y los
contrastes. Omite la limpieza de checkpoints y cualquier captura. Para una VM apagada que permita `powered_off: start`
usa la definición inactiva, que puede carecer de parte de la cadena. El resultado puede cambiar cuando arranque o
cuando libvirt y NBD comprueben los bitmaps.

Un FULL relee el disco, pero Restic deduplica lo que ya estaba guardado: cuesta lectura y CPU, no tanto espacio.

**Cortes de energía.** Si QEMU termina de forma brusca, los bitmaps quedan inconsistentes. Tras un corte, *todas* las VM
del hipervisor necesitan un FULL a la vez, y por eso el límite de FULL simultáneos es independiente del de
incrementales.

Los límites son `parallel` y `parallel_full`, los dos 1 por defecto, y valen dentro de una ejecución de `virtkeep
backup`. Las VM obtienen su primer turno de `parallel` en el orden de la configuración o de la línea de órdenes.
En ese momento empieza a contar `elapsed`. Si hay varias VM en paralelo, pueden llegar a `parallel_full` en otro
orden. Mientras espera esa plaza, la VM cede su turno general y, si solo está encendida para la copia, se apaga.
Antes de leer recupera un turno general. La espera cuenta para `elapsed` y queda fuera de `timeout`.
Healthchecks recibe el inicio cuando la lectura va a empezar.

**Contraste periódico.** Una región mal capturada se heredaría en todos los snapshots siguientes. Cada cierto tiempo
(`compare_every`, desactivado por defecto) o con `virtkeep backup -compare`, un incremental lee la VM entera:

- Usa el checkpoint de siempre, así que sabe qué regiones no deberían haber cambiado. `restic diff` dice cuáles son
  distintas en el repositorio, sin descargar datos.
- Para una región nueva sin escritura registrada se comprueba si contiene solo ceros. En ese caso se omite.
  Si contiene datos, se reutiliza la lectura mediante un fichero temporal. El staging usa ese mismo fichero y ambas
  operaciones respetan las reservas de las demás VM.
- Si hay alguna, la copia nueva ya es correcta y se conserva, pero la ejecución falla y avisa: las copias anteriores
  tienen el contenido viejo de esas regiones.
- La fecha de la última lectura completa va en el manifiesto y pasa de una copia a la siguiente. Un FULL también cuenta.
  Una fecha muy futura, de cuando el reloj estaba mal, no aplaza el contraste.
- Ocupa un turno de FULL, porque cuesta la misma lectura.

## 6. Reconciliación tras una interrupción

El UUID de ejecución figura en el nombre del checkpoint y en las etiquetas del snapshot. Con eso basta para saber qué
pasó, sin guardar nada más. Al empezar, con la VM bloqueada:

1. Cerrar el job de backup si sigue abierto y es de virtkeep, que se reconoce por su socket NBD. Si es de otro programa,
   terminar con error: un segundo backup esperaría unos 30 segundos antes de fallar.
2. Desmontar el árbol FUSE y borrar scratch y staging propios. Un montaje huérfano se detecta porque su dispositivo es
   distinto del de su directorio padre: no siempre da `ENOTCONN`, porque el núcleo responde con atributos en caché.
3. Comparar los checkpoints de la serie en libvirt con sus snapshots. La tabla describe el modo clásico
   sin otras series. En [rotación](#rotación-de-repositorios) se elige el padre entre los checkpoints
   del medio conectado y se difieren los borrados y fusiones hasta verificar la copia nueva.

| Checkpoints | Snapshot del más reciente | Acción |
| --- | --- | --- |
| Ninguno | — | FULL |
| C1 | Completo | Incremental desde C1 |
| C1 | Falta, está incompleto o ha perdido datos | Borrar C1 y hacer un FULL |
| C1 → C2 | Completo | Borrar C1; incremental desde C2 |
| C1 → C2 | Falta, está incompleto o ha perdido datos | Fusionar C2 con C1. Si falla, FULL antes de borrarlos |
| Cualquiera | El repositorio no responde | Terminar con error sin modificar los checkpoints |

El filtro de Restic por `vm` puede devolver un snapshot con dos UUID diferentes. Se comprueba que el UUID
sea inequívoco y coincida con el dominio. Un conflicto en `vm`, `run` o `files` descarta ese candidato
como padre. También se exige, con y sin rotación, que el manifiesto del candidato coincida con el UUID
del dominio, el `run` y el nombre del checkpoint. Si no queda otro válido, se hace un FULL
([ADR 27](docs/adr/0027-etiquetas-contradictorias.md)).

Si el snapshot está completo pero el tamaño de región, los discos o su identidad impiden continuar, se conserva
el checkpoint hasta verificar el FULL. También se respeta la
[fecha del último punto fiable](docs/adr/0007-fecha-de-captura.md).

Se respeta el orden de padres e hijos que devuelve libvirt. Un reloj atrasado puede fechar un hijo antes que su
padre. Si los checkpoints de virtkeep forman ramas separadas, se hace un FULL antes de retirar un padre válido.

Este es también el camino normal: no hay un modo de recuperación aparte.

Con Ctrl+C, `SIGTERM` o al cerrarse el terminal, la copia se abandona, se cierra el job y se borra el checkpoint nuevo.
`nohup` la protege del cierre del terminal.

El bloqueo se toma por UUID. Si al consultar de nuevo el nombre se obtiene otro UUID, se interrumpe la copia
sin arrancar, copiar ni apagar la VM sustituta.

Una VM puede esperar horas a que le llegue el turno. Sus discos se vuelven a leer justo antes de empezar. Si se ha
conectado otro y la configuración lo incluye, se hace un FULL. Si la VM se ha apagado, se aplica `powered_off`. Si
libvirt se ha reiniciado, la conexión se abre de nuevo; durante una copia, en cambio, perderla es un fallo.

Si la verificación rechaza un snapshot, borrar primero el checkpoint nuevo y después el snapshot, para que una
interrupción entre ambos no lo dé por bueno.

## 7. VM apagadas

libvirt responde «cannot perform disk backup for inactive domain». La política `powered_off` es general o de cada VM:

- `fail` (por defecto): la copia de esa VM falla y no se toca nada.
- `start`: antes de cada arranque en pausa, virtkeep comprueba que puede abrir el repositorio con `restic cat config`.
  Si falla, la VM sigue apagada. Si la arranca, hace la copia de siempre y la apaga al terminar. La serie de
  incrementales continúa y el manifiesto indica `powered-off` si la VM seguía sin ejecutarse al iniciar la captura.

No se arrancan las que tienen la memoria guardada (`managedsave`) o usan dispositivos físicos del anfitrión, incluidos
los discos `nvme`, ni las que otra ejecución está copiando. Si alguien reanuda la VM durante la copia, virtkeep no la
apaga. El [ADR 4](docs/adr/0004-vm-apagadas.md) explica por qué y qué efectos tiene en el hipervisor.

## 8. Freeze y thaw

La política `freeze` es general o de cada VM: `never`, `try` (por defecto; si no se puede, la copia es
`crash-consistent`) o `require` (si no se puede, la copia falla). El manifiesto guarda la consistencia obtenida.

- Con `freeze: try`, `freeze_every: 24h` permite espaciar los intentos desde la última congelación conseguida.
  Se configura en `backup` o por VM. Cero conserva el intento en cada copia. `require` sigue exigiéndolo siempre.
  Véase [ADR 9](docs/adr/0009-manifiesto-v2.md).
- El freeze dura solo lo que tarda `DomainBackupBegin`, nunca la lectura de datos.
- El thaw se ejecuta siempre, con un contexto propio que no herede la cancelación del job.
- Si el thaw falla, se repite durante dos minutos. Si sigue fallando, la copia se abandona con un error grave: el
  invitado puede estar bloqueado, y se arregla con `virsh domfsthaw`. Tampoco se intenta un FULL, aunque el checkpoint
  esté roto: si terminase bien, nadie sabría que hay que descongelarlo.
- El freeze espera como mucho un minuto. Si falla o no responde también se hace thaw, porque el invitado puede obedecer
  tarde. Eso libera además a un invitado que quedó congelado porque mataron a virtkeep entre las dos órdenes. Si el
  agente rechaza las dos órdenes, o no responde a ninguna, no ha congelado nada y se aplica la política.
- Si al hacer thaw ya no quedaba nada congelado, el invitado no esperó (Windows lo hace a los pocos segundos): la copia
  es `crash-consistent`.
- No se cambia el tiempo de espera del agente en libvirt, porque afectaría a otros programas.

La NVRAM y el TPM se leen justo después de iniciar el backup, así que no son estrictamente del mismo instante que los
discos. Tampoco lo es la lectura de la propia NVRAM: si el firmware la está escribiendo, durante el arranque, la copia
puede mezclar dos estados.

Si una VM tiene [hooks locales](docs/adr/0029-hooks-locales.md) (`hooks.pre` y `hooks.post`), `pre` se ejecuta sin
shell justo antes de congelar e iniciar `DomainBackupBegin`, y `post` se ejecuta siempre al concluir el intento con un
contexto no cancelado, sin exponer las variables `RESTIC_*`.

## 9. Pruebas obligatorias

Las marcadas con ✔ están en `internal/integration` y se ejecutan con `make test-integration` y `make test-system`.

- ✔ FULL y 30 incrementales, comparando con una imagen de referencia.
- ✔ Rotación entre cinco repositorios, restauración de ambos discos tras cada copia, rechazo de un
  destino ausente o desconocido y retirada explícita de un repositorio intermedio.
- ✔ Pérdida de acceso al repositorio durante la captura y recuperación de dos series tras una caída de QEMU.
- ✔ Escrituras antes, durante y después de la captura, y descartes (`TRIM`) entre copias.
- Descartes durante la captura.
- ✔ Dos discos escritos a la vez: ambos deben quedar en el mismo instante.
- ✔ Matar virtkeep a lo largo de todo el flujo, con `SIGKILL` y con `SIGTERM`.
- ✔ Que termine el programa que lee el log.
- ✔ Matar virtkeep dos veces mientras libvirt inicia el backup: libvirt completa las llamadas de un programa que ya no
  existe, así que hay un job activo y otro esperando. La copia siguiente cierra los dos antes de congelar al invitado.
- ✔ Restic falla antes de guardar, guarda un snapshot parcial, o guarda bien y virtkeep muere antes de borrar el
  checkpoint anterior.
- ✔ Todas las filas de la tabla del apartado 6.
- ✔ Dos ejecuciones simultáneas sobre la misma VM.
- ✔ Repositorio remoto caído al empezar y a mitad de la subida.
- ✔ Repositorio que ha perdido datos del padre, antes y después de `restic repair snapshots`.
- ✔ Scratch a punto de llenarse mientras el invitado escribe: se abandona la copia y no falla ninguna escritura (solo
  con `make test-system`).
- ✔ Staging: el job está cerrado al empezar la subida, lo que se escribe durante ella no entra en la copia y una subida
  fallida no pierde cambios.
- ✔ Staging sin espacio (prueba unitaria).
- ✔ libvirt terminado con `SIGKILL` durante la captura: QEMU sigue con el job y la copia siguiente lo cierra.
- ✔ libvirt reiniciado mientras otra copia espera su turno.
- ✔ libvirt perdido al cerrar la conexión, con el snapshot ya guardado: es un aviso y no un fallo de la copia.
- ✔ Un Linux real que no deja de escribir en dos discos. La VM restaurada arranca con su UEFI, y ella misma comprueba
  sus sistemas de ficheros, las huellas de sus archivos y que los dos discos son del mismo instante (con
  `VIRTKEEP_GUEST_IMAGE`).
- ✔ QEMU terminado con `SIGKILL`: el bitmap inconsistente fuerza un FULL.
- ✔ Cambio de tamaño.
- ✔ Discos raw y qcow2 antiguos junto a otro con incrementales, y conversión de un formato a otro.
- ✔ VM sin ningún disco con registro.
- ✔ Disco conectado mientras la VM espera su turno.
- ✔ Selección de discos, incremental con reglas equivalentes y FULL al cambiar los discos seleccionados.
- ✔ Sustitución de una imagen con el mismo bitmap, snapshot externo y block commit.
- Disco retirado.
- ✔ Checkpoints de otra herramienta en el mismo dominio.
- ✔ VM apagada, VM en pausa y VM que alguien reanuda durante su copia.
- ✔ VM apagada que espera su turno, y VM que se apaga mientras espera (prueba unitaria).
- ✔ VM apagada que dejó en pausa una copia interrumpida, y VM con la memoria guardada, que no se arranca.
- VM migrada.
- ✔ Freeze de los sistemas de ficheros de un Linux real, que quedan sin cambios pendientes en el diario, y rechazo del
  freeze. El agente es uno de prueba: la imagen no tiene el de QEMU.
- ✔ Agente ausente, freeze sin respuesta y thaw fallido (pruebas unitarias).
- ✔ Freeze con el agente de QEMU en Linux y Windows. Las dos pruebas fueron manuales y se describen en
  [`docs/COMPATIBILITY.md`](docs/COMPATIBILITY.md).
