# ADR 4. Arrancar en pausa las VM apagadas

- **Estado:** aceptado
- **Fecha:** 2026-12-24

## Contexto

libvirt solo copia dominios activos, y el registro de bloques modificados solo se puede consultar con QEMU en marcha.
Una VM apagada se puede copiar de dos maneras: arrancarla en pausa, o leer su disco con `qemu-nbd`. La segunda exige
otro camino de lectura y manipular los bitmaps por fuera de libvirt, y no impide que alguien arranque la VM mientras
tanto y se corrompa el disco.

## Decisión

Con `powered_off: start`, virtkeep arranca la VM en pausa, hace la copia de siempre y la apaga. No es el valor por
defecto, porque arrancar una VM tiene efectos en el hipervisor.

La VM lleva una marca en los metadatos vivos de libvirt, que desaparecen al apagarse. Así la ejecución siguiente reconoce
y apaga la que dejó otra interrumpida, sin guardar estado fuera de libvirt.

Solo se apaga si sigue en pausa y no ha usado nunca sus discos. Si alguien la reanuda, pasa a ser suya: se retira la
marca y sigue como esté.

No se arranca una VM que tenga:

- **La memoria guardada** (`managedsave`): libvirt la restauraría y borraría el fichero, y al apagarla se perdería.
- **Dispositivos físicos del anfitrión** (`hostdev` y discos `nvme`): arrancarla se los quitaría al anfitrión o a otra VM.

## Consecuencias

- La serie de incrementales continúa igual, porque el apagado ordenado de QEMU conserva el bitmap.
- El manifiesto indica `powered-off`. No hace falta el agente, aunque `freeze` sea `require`.
- Mientras dura la copia, la VM ocupa memoria y redes, y se ejecutan los hooks de libvirt. Quien quiera usarla tiene que
  reanudarla: `virsh start` responde que ya está activa. Si tiene que esperar a que se lean otras VM enteras, se apaga y
  se vuelve a arrancar cuando le toca.
- Si virtkeep muere entre el arranque y la marca, que son dos llamadas seguidas, la VM queda en pausa y sin marca. Hay
  que apagarla a mano.
- Una VM que no ha cambiado también se arranca. Saber que no hay cambios exige consultar el bitmap, y para eso tiene que
  estar activa.
