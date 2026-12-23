# Hoja de ruta

Una fase no termina sin `make check` correcto, pruebas automatizadas y evidencia reproducible.

## Fase 0 — Validar el circuito completo

Ya comprobado con los prototipos de `spikes/` (ver `RESTIC_DESIGN.md`, apartado 4): Restic reutiliza regiones que
devuelven `EIO`, la escala equivalente a 1 TiB, la lectura de bitmaps con go-nbd, la detección de snapshots incompletos
y la lectura de archivos de una copia sin restaurarla.

Pendiente, con una VM de laboratorio:

- FULL e incremental con libvirt, `digitalocean/go-libvirt` y NBD.
- Ciclo del checkpoint: éxito, fallo y fusión al borrar el nuevo.
- Que cerrar el job con `DomainAbortJob` conserva el checkpoint nuevo.
- Descartes (`TRIM`) y su efecto en el bitmap.
- Qué ocurre cuando se llena el scratch.
- Lectura de NVRAM y TPM.
- Repositorio remoto con REST server, con staging y sin él.
- `docs/COMPATIBILITY.md` con las versiones exactas y las mínimas propuestas.

**Salida:** criterios de aceptación 1, 3 y 5 de `SPEC.md` demostrados con hashes.

## Fase 1 — FULL utilizable

- `virtkeep version`, `doctor`, `list`, `backup`, `snapshots`, `status` y `restore`.
- Configuración en un único formato, logs y bloqueo por VM.
- Captura, árbol de regiones, invocación de Restic y verificación.
- XML, NVRAM y TPM.
- Repositorio primario local o remoto.

**Salida:** criterios 1, 7 y 9.

## Fase 2 — Incrementales continuos

- Checkpoints, reconciliación, staging y vigilancia del espacio.
- Freeze y thaw.
- Límites de concurrencia.
- Medición de rendimiento frente a virtnbdbackup, con la misma VM, los mismos cambios y el mismo destino: duración del
  job, tiempo total, CPU, memoria, datos leídos y espacio ocupado. Publicar el método y los resultados, también si no
  son favorables.

**Salida:** criterios 2, 4, 5 y 6.

## Fase 3 — Consolidar y navegar

- `virtkeep consolidate`, también desde otra máquina.
- `virtkeep browse`.

**Salida:** criterios 8 y 10. Con esta fase queda completo el objetivo del proyecto.

## Fase 4 — Operación

- VM apagadas.
- Discos raw y LVM.
- Contraste periódico, `check` programado y `virtkeep verify --restore`.
- Repositorios secundarios.
- Avisos de copias atrasadas.

**Salida:** un mes de uso real sin intervención manual y prueba con un secundario desconectado.

## Más adelante

Modo servicio, API o interfaz web, solo si el uso de la CLI demuestra que hacen falta y siempre dentro del mismo
binario.

## Decisiones que requieren un ADR

| Decisión | Estado |
| --- | --- |
| Modelo de regiones frente a packs y deltas propios | Decidido; redactar el ADR con la evidencia |
| Un solo binario, sin CGO | Decidido |
| Sin base de datos ni estado local | Decidido |
| Tamaño de región por defecto | Inicial de 4 MiB; medir |
| Límite y ubicación de scratch y staging | Pendiente |
| Tratamiento de VM apagadas | Pendiente |
| `restic mount` como fuente para navegar | Funciona en local; medir en remoto |
| Montaje de los sistemas de ficheros del invitado | `guestmount` por defecto; validar |
