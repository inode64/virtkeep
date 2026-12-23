# Diseño de las copias continuas y los checkpoints

## 1. Conceptos

- **Checkpoint**: instante registrado por libvirt a partir del cual QEMU anota los bloques modificados en un bitmap
  persistente dentro del qcow2.
- **Checkpoint confirmado**: el asociado al último snapshot verificado. Normalmente es el único que existe.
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
- Al fallar, borrar C2 con la API normal, nunca con la opción de «solo metadatos», que no fusiona los cambios.
- No tocar los bitmaps con `qemu-img` ni con QMP.
- Nombrar los checkpoints `virtkeep-<uuid de ejecución>` y no borrar los que no tengan ese prefijo: pueden ser de otra
  herramienta.

## 3. Varios discos

Todos los discos de la VM van en el mismo job. Un disco sin bitmap (raw, LVM o recién añadido) puede ir en modo `full`
dentro de un job incremental mediante el atributo `backupmode` de su elemento `<disk>`.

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

- Si las regiones modificadas caben en el límite de staging, se usa staging.
- Si no caben, como suele pasar en un FULL grande, se lee bajo demanda.

En ambos casos:

- Comprobar el espacio libre antes de empezar y vigilarlo durante la captura.
- Al llegar al umbral, abortar la copia: tiene prioridad que la VM siga funcionando.
- Determinar en la Fase 0 qué hace QEMU si el scratch se llena (si falla la copia o la escritura del invitado). Hasta
  saberlo, el umbral es obligatorio.

## 5. Cuándo hacer FULL

- No hay checkpoint confirmado o no existe en libvirt.
- El snapshot padre no está en el repositorio.
- El bitmap falta o está marcado como inconsistente.
- El servidor NBD no ofrece el contexto del bitmap.
- Ha cambiado el tamaño de un disco, su identidad o su cadena de backing files de un modo no validado.
- La VM se ha restaurado o recreado.
- Ha cambiado el tamaño de región.
- Lo pide el usuario o la política de contraste.

Un FULL relee el disco, pero Restic deduplica lo que ya estaba guardado: cuesta lectura y CPU, no tanto espacio.

**Cortes de energía.** Si QEMU termina de forma brusca, los bitmaps quedan inconsistentes. Tras un corte, *todas* las VM
del hipervisor necesitan un FULL a la vez, y por eso el límite de FULL simultáneos es independiente del de
incrementales.

**Contraste periódico.** Una región mal capturada se heredaría en todos los snapshots siguientes. Una lectura completa
periódica, configurable, detecta esas diferencias y las corrige. Debe avisar si encuentra una región distinta que el
bitmap no había marcado.

## 6. Reconciliación tras una interrupción

El UUID de ejecución figura en el nombre del checkpoint y en las etiquetas del snapshot. Con eso basta para saber qué
pasó, sin guardar nada más. Al empezar, con la VM bloqueada:

1. Cerrar el job de backup si sigue abierto y es de virtkeep.
2. Desmontar el árbol FUSE y borrar scratch y staging propios.
3. Comparar los checkpoints de virtkeep en libvirt con sus snapshots:

| Checkpoints | Snapshot del más reciente | Acción |
| --- | --- | --- |
| Ninguno | — | FULL |
| C1 | Completo | Incremental desde C1 |
| C1 | Falta o está incompleto | Borrar C1 y hacer un FULL |
| C1 → C2 | Completo | Borrar C1; incremental desde C2 |
| C1 → C2 | Falta o está incompleto | Borrar C2 y volver a evaluar C1 |
| Cualquiera | El repositorio no responde | No tocar nada y terminar con error |

Este es también el camino normal: no hay un modo de recuperación aparte.

Si la verificación rechaza un snapshot, borrar primero el checkpoint nuevo y después el snapshot, para que una
interrupción entre ambos no lo dé por bueno.

## 7. VM apagadas

libvirt responde «cannot perform disk backup for inactive domain». Opciones para un ADR:

- **Arrancar en pausa** (`VIR_DOMAIN_START_PAUSED`) mientras dura la copia. Admite checkpoints, pero reserva la memoria
  y los dispositivos de la VM.
- **Leer el disco directamente** con `qemu-nbd` en solo lectura, si se puede garantizar que nadie arranca la VM mientras
  tanto.

Si la VM no se ha arrancado desde el último punto, no hay nada que copiar. Hay que demostrarlo, no suponerlo por el
estado del dominio.

## 8. Freeze y thaw

- El freeze dura solo lo que tarda `DomainBackupBegin`, nunca la lectura de datos.
- El thaw se ejecuta siempre, con un contexto propio que no herede la cancelación del job.
- Si el thaw falla, reintentar y registrar un error grave: el invitado puede estar bloqueado.

La NVRAM y el TPM se leen justo después de iniciar el backup, así que no son estrictamente del mismo instante que los
discos. Documentarlo en la ayuda.

## 9. Pruebas obligatorias

- FULL y 30 incrementales, comparando con una imagen de referencia.
- Escrituras y descartes (`TRIM`) antes, durante y después de la captura.
- Dos discos escritos a la vez: ambos deben quedar en el mismo instante.
- Matar virtkeep en cada paso del flujo.
- Restic falla antes de guardar, guarda un snapshot parcial, o guarda bien y virtkeep muere antes de borrar el
  checkpoint anterior.
- Todas las filas de la tabla del apartado 6.
- Dos ejecuciones simultáneas sobre la misma VM.
- Repositorio remoto caído al empezar y a mitad de la subida.
- Scratch y staging llenos.
- QEMU terminado con `SIGKILL`: el bitmap inconsistente fuerza un FULL.
- Cambio de tamaño, disco añadido, disco retirado, snapshot externo y block commit.
- Checkpoints de otra herramienta en el mismo dominio.
- VM apagada, en pausa y migrada.
- Agente ausente, freeze fallido y thaw fallido.
