# Hoja de ruta

Una fase no termina sin `make check` correcto, pruebas automatizadas y evidencia reproducible.

## Fase 0 — Validar el circuito completo

Terminada el 2026-12-24. `make test-integration` arranca un libvirt propio sin root, y `make test-system` otro como root
donde QEMU corre con otro usuario. Comprueban con discos reales:

- Criterios de aceptación 1, 2, 3, 5 y 6 de `SPEC.md`.
- Criterio 4 en parte: muertes de virtkeep a lo largo de todo el flujo, de libvirt durante la captura y de QEMU entre dos
  copias.
- Criterio 7 en parte: un Linux con dos discos y UEFI, copiado mientras escribe, se restaura y arranca. Se hizo en el
  mismo hipervisor, después de borrar la VM original. El 2026-12-28 un Windows con UEFI y un disco se restauró en otro
  hipervisor y arrancó.
- Repositorio remoto con REST server, directo y con una copia local intermedia (`restic copy`).
- Las versiones mínimas de [`docs/COMPATIBILITY.md`](docs/COMPATIBILITY.md).

De `spikes/` queda la prueba de escala, que se elimina cuando su fase tenga pruebas.

## Fase 1 — FULL utilizable

Hecho: la copia en un repositorio local o remoto con `version`, `doctor`, `backup` y `restore`, el bloqueo por VM, el
fichero de configuración con la selección de discos por VM, las consultas `list`, `snapshots` y `status`, logs con el
UUID de ejecución, avisos de errores y de copias atrasadas (Healthchecks, correo, Slack, Telegram y webhook), la
definición de la VM restaurada con las rutas nuevas y MCP con consultas por defecto y acciones opcionales.

**Salida:** criterios 1, 7 y 9.

## Fase 2 — Incrementales continuos

- ✔ Medición de rendimiento frente a virtnbdbackup, con la misma VM, los mismos cambios y el mismo destino:
  [`docs/PERFORMANCE.md`](docs/PERFORMANCE.md).
- ✔ Discos raw, LVM y otros sin bitmap persistente, que se leen enteros en cada copia.

**Salida:** criterios 2, 4, 5 y 6.

## Fase 3 — Consolidar y navegar

- ✔ `virtkeep consolidate`, también desde otra máquina.
- ✔ `virtkeep browse`.

**Salida:** criterios 8 y 10. Con esta fase queda completo el objetivo del proyecto.

## Fase 4 — Operación

- ✔ VM apagadas.
- ✔ Contraste periódico.
- ✔ `check` programado y `virtkeep verify -restore`.
- ✔ Repositorios secundarios.
- ✔ [Repositorios rotatorios con incrementales independientes](README.es.md#discos-usb-rotatorios).
- ✔ Prueba con un secundario desconectado.
- ✔ Copias en caliente de varias VM, relectura de todos los datos y restauración de prueba de una VM.
  [Tiempos de copia y recuperación](docs/PERFORMANCE.md#cuatro-vm-en-marcha).
- ✔ Instalación: `make install`, timers de systemd, ejemplo de cron, ebuild y un `release.yml` que adjunta el binario y
  un `.deb` a cada versión publicada.
- [Versión 1.0.0](CHANGELOG.md) preparada para publicar con la etiqueta `v1.0.0`. El flujo de publicación
  comprueba el archivo de Linux x86-64, el paquete Debian y las sumas SHA-256 antes de adjuntarlos.

**Salida:** un mes de uso real sin intervención manual.

## Más adelante

Modo servicio, API o interfaz web, solo si el uso de la CLI demuestra que hacen falta y siempre dentro del mismo
binario.

## Decisiones que requieren un ADR

| Decisión | Estado |
| --- | --- |
| Modelo de regiones frente a packs y deltas propios | [ADR 1](docs/adr/0001-modelo-de-regiones.md) |
| Un solo binario, sin CGO | [ADR 2](docs/adr/0002-un-solo-binario-sin-cgo.md) |
| Sin base de datos ni estado local | [ADR 3](docs/adr/0003-sin-estado-local.md) |
| Tamaño de región por defecto | 4 MiB, [medido](docs/PERFORMANCE.md) |
| Límite y ubicación de scratch y staging | Reserva de 1 GiB; staging solo con un repositorio remoto y hasta 16 GiB |
| Tratamiento de VM apagadas | [ADR 4](docs/adr/0004-vm-apagadas.md) |
| Identidad de los discos al verificar y restaurar | [ADR 5](docs/adr/0005-validacion-de-discos.md) |
| Continuidad de las imágenes con bitmap | [ADR 6](docs/adr/0006-continuidad-de-imagenes.md) |
| Fecha del incremental tras un retroceso del reloj | [ADR 7](docs/adr/0007-fecha-de-captura.md) |
| Historial de una VM renombrada | [ADR 8](docs/adr/0008-identidad-de-vm.md) |
| Metadatos de captura | [ADR 9](docs/adr/0009-manifiesto-v2.md) |
| Volúmenes de libvirt | [ADR 10](docs/adr/0010-volumenes-locales.md) |
| Selección de discos por VM | [ADR 11](docs/adr/0011-seleccion-de-discos.md) |
| Selección explícita del fichero, el repositorio y los discos | [ADR 12](docs/adr/0012-seleccion-explicita.md) |
| Operaciones MCP con escritura | [ADR 14](docs/adr/0014-operaciones-mcp.md) |
| Control local de montajes | [ADR 13](docs/adr/0013-montajes.md) |
| Recuperar por fecha o última copia | [ADR 15](docs/adr/0015-seleccion-temporal.md) |
| Rescate explícito de copias incompletas | [ADR 16](docs/adr/0016-rescate.md) |
| Series independientes por repositorio rotatorio | [ADR 17](docs/adr/0017-rotacion.md) |
| Rechazo de una selección de máquinas nula | [ADR 18](docs/adr/0018-seleccion-nula.md) |
| Validación de las rutas de la línea de órdenes | [ADR 19](docs/adr/0019-rutas-de-la-linea-de-ordenes.md) |
| Valor obligatorio en cada regla de retención | [ADR 20](docs/adr/0020-valores-de-retencion.md) |
| Selección de copias al cambiar la hora local | [ADR 21](docs/adr/0021-limites-del-dia-local.md) |
| Rechazo de un mapa nulo de secundarios | [ADR 22](docs/adr/0022-secundarios-nulos.md) |
| Rechazo de un destino principal sin valor | [ADR 23](docs/adr/0023-repositorio-principal-vacio.md) |
| Selección de discos y formato al restaurar | [ADR 24](docs/adr/0024-opciones-de-restauracion-vacias.md) |
| Selección de repositorio y máquinas en MCP | [ADR 25](docs/adr/0025-selectores-nulos-mcp.md) |
| Identidad única por VM al consultar el estado | [ADR 26](docs/adr/0026-identidad-unica-en-estado.md) |
| Etiquetas contradictorias en un snapshot | [ADR 27](docs/adr/0027-etiquetas-contradictorias.md) |
| Descubrimiento automático de VM por filtros y etiquetas | [ADR 28](docs/adr/0028-descubrimiento-automatico.md) |
| Hooks locales pre y post-backup | [ADR 29](docs/adr/0029-hooks-locales.md) |
| `restic mount` como fuente para navegar | Funciona en local; medir en remoto |
| Montaje de los sistemas de ficheros del invitado | `guestmount`, o el disco como fichero |
