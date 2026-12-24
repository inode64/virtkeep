# Hoja de ruta

Una fase no termina sin `make check` correcto, pruebas automatizadas y evidencia reproducible.

## Fase 0 — Validar el circuito completo

Terminada el 2026-12-24. `make test-integration` arranca un libvirt propio sin root, y `make test-system` otro como root
donde QEMU corre con otro usuario. Comprueban con discos reales:

- Criterios de aceptación 1, 2, 3, 5 y 6 de `SPEC.md`.
- Criterio 4 en parte: muertes de virtkeep a lo largo de todo el flujo, de libvirt durante la captura y de QEMU entre dos
  copias.
- Criterio 7 en parte: un Linux con dos discos y UEFI, copiado mientras escribe, se restaura y arranca. Se hizo en el
  mismo hipervisor, después de borrar la VM original.
- Repositorio remoto con REST server, directo y con una copia local intermedia (`restic copy`).
- Las versiones mínimas de [`docs/COMPATIBILITY.md`](docs/COMPATIBILITY.md).

El código es el mínimo para eso, con lectura bajo demanda. **No usarlo todavía con VM de producción.**

De `spikes/` quedan la prueba de escala y la navegación por archivos; se eliminan cuando sus fases tengan pruebas.

## Fase 1 — FULL utilizable

Hecho: la copia en un repositorio local o remoto con `version`, `doctor`, `backup` y `restore`, el bloqueo por VM, el
fichero de configuración, con la lista de VM y los discos excluidos, y las consultas `list`, `snapshots` y `status`.
Falta:

- El UUID de ejecución en todos los logs.
- Generar el XML de la VM restaurada con las rutas nuevas.
- Integración con Healthchecks.
- Notificaciones de errores y avisos de copias atrasadas, por los canales que se definan en el fichero de configuración.
- MCP, solo con consultas.

**Salida:** criterios 1, 7 y 9.

## Fase 2 — Incrementales continuos

- Staging.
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
| Modelo de regiones frente a packs y deltas propios | [ADR 1](docs/adr/0001-modelo-de-regiones.md) |
| Un solo binario, sin CGO | [ADR 2](docs/adr/0002-un-solo-binario-sin-cgo.md) |
| Sin base de datos ni estado local | [ADR 3](docs/adr/0003-sin-estado-local.md) |
| Tamaño de región por defecto | Inicial de 4 MiB; medir |
| Límite y ubicación de scratch y staging | Reserva de 1 GiB para el scratch; staging pendiente |
| Tratamiento de VM apagadas | Pendiente; arrancar en pausa funciona |
| `restic mount` como fuente para navegar | Funciona en local; medir en remoto |
| Montaje de los sistemas de ficheros del invitado | `guestmount` por defecto; validar |
