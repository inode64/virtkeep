# Rendimiento

## Cuatro VM en marcha

Medimos una copia completa y la incremental siguiente de cuatro VM con once discos qcow2 y 660 GiB de capacidad
virtual en total. Usamos libvirt 12.6.0, QEMU 10.2.3, regiones de 4 MiB y un repositorio local en RAID con
Restic 0.20.0 y paquetes de 64 MiB.

| Medida | Completa | Incremental | Reducción |
| --- | ---: | ---: | ---: |
| Tiempo de las cuatro VM | 50 min 47 s | 40 s | 98,7 % |
| Datos leídos | 652,59 GiB | 5,12 GiB | 99,2 % |
| Datos añadidos al repositorio | 246,72 GiB | 446,28 MiB | 99,8 % |

Entre las dos capturas de cada VM pasaron de 16 a 52 minutos. En ese intervalo cambiaron 1,34 GiB. Las escrituras
dispersas explican que hubiera que leer más. Al cambiar un bloque se lee su región entera. Restic deduplica y comprime
los datos antes de guardarlos. Los porcentajes comparan estas dos ejecuciones de virtkeep con distinta carga.

Cada VM quedó con dos puntos completos y consistentes a nivel de sistema de archivos. Se comprobaron los ocho puntos
con `virtkeep verify -all -read 100%`. La restauración de prueba de una VM con dos discos de 50 GiB en total tardó
3 min 26 s. Se hizo en un directorio temporal, sin arrancar la copia. El kernel de arranque externo se guardó y se
verificó por separado, como requieren los [arranques directos](COMPATIBILITY.md).

### Cómo medir una copia nocturna

1. Comprueba con `virtkeep backup -dry-run` qué máquinas necesitan una lectura completa. Mide el tiempo transcurrido
   de principio a fin de cada ejecución de `virtkeep backup`. Si las VM se copian en paralelo, sus tiempos se solapan.
2. Suma por ejecución los campos de los mensajes `the backup is stored`. En una incremental, `changed_bytes` mide
   los bloques modificados. `read_bytes` incluye los archivos leídos y `stored_bytes` mide lo añadido tras la
   compresión. El crecimiento en disco también depende de los índices y demás archivos del repositorio.
3. Repite con el intervalo y la carga de trabajo habituales. Comprueba la última copia de cada VM con
   `virtkeep status`. Para medir una restauración, elige el ID en `virtkeep snapshots`, comprueba que haya espacio
   en `backup.directory` y ejecuta `virtkeep verify -snapshot ID -restore` con ese ID.

## Ajuste de escritura en NFS

En un repositorio NFS sobre discos mecánicos se hicieron dos escrituras de 4 GB por tamaño de paquete de Restic,
sin otra carga en el destino. Subir de 16 a 64 MiB mejoró la velocidad media de escritura un **16,5 %**.

| Tamaño objetivo | Primera escritura | Segunda escritura | Media |
| --- | ---: | ---: | ---: |
| 16 MiB | 125 MB/s | 124 MB/s | 124,5 MB/s |
| 64 MiB | 142 MB/s | 148 MB/s | 145 MB/s |
| 128 MiB | 153 MB/s | 150 MB/s | 151,5 MB/s |

Para probar 64 MiB, añade la variable en `restic.environment` de la configuración existente.

```yaml
restic:
  environment:
    RESTIC_PACK_SIZE: "64"
```

El tamaño del paquete de Restic es independiente de `backup.region_size`, que determina cuánto hay que leer al
cambiar un bloque. Antes de elegir un tamaño, mide también el coste de la limpieza. Cuando Restic recupera espacio
de un paquete parcialmente utilizado, tiene que volver a escribir los datos que se conservan.

## Comparación con virtnbdbackup

En esta prueba local, virtkeep tardó más y consumió más CPU que virtnbdbackup. Restic empleó la mayor parte del
tiempo de CPU en trocear, cifrar y comprimir los datos. El FULL de virtkeep ocupó menos espacio. Cada punto se
puede restaurar directamente, sin aplicar una cadena de incrementales.

### Resultados

La tabla muestra la mediana de al menos 6 copias completas y 12 incrementales de cada programa, con los mismos datos
y los mismos cambios (2026-12-24).

| | FULL, virtkeep | FULL, virtnbdbackup | Incremental, virtkeep | Incremental, virtnbdbackup |
| --- | --- | --- | --- | --- |
| Tiempo total | 11,0 s | 4,6 s | 5,7 s | 2,5 s |
| Duración del job | 10,2 s | 4,3 s | 4,1 s | 2,3 s |
| CPU del programa | 14,0 s | 3,4 s | 5,2 s | 0,4 s |
| CPU de QEMU | 1,4 s | 1,1 s | 0,4 s | 0,1 s |
| Memoria máxima de un proceso | 370 MiB | 276 MiB | 347 MiB | 180 MiB |
| Espacio que ocupa | 1030 MiB | 1160 MiB | 275 MiB | 142 MiB |

- **El tiempo depende de los núcleos libres.** El equipo tenía otros trabajos y los tiempos varían mucho: el FULL de
  virtkeep, entre 4,6 y 18,9 s; el de virtnbdbackup, entre 3,4 y 5,8 s. Con el equipo más libre, la diferencia fue de
  4,6 s frente a 3,7 s. Los tiempos de CPU sí son estables.
- **El coste es de Restic.** Una copia con `restic` de los mismos discos en raw, sin virtkeep ni libvirt, gastó 12,2 s de
  CPU.
- **El incremental es el peor caso del modelo de regiones.** Hay 256 cambios de 64 KiB repartidos por todo un disco, uno
  en cada región de 4 MiB, así que se lee 1 GiB de datos por 144 MiB de cambios. virtnbdbackup lee solo los bloques
  modificados.

La memoria es la del proceso mayor, que en virtkeep es Restic.

### Método

[`tools/benchmark.sh`](../tools/benchmark.sh) crea dos VM iguales, cada una para un programa, en un libvirt propio. Cada
ronda hace un FULL y dos incrementales con cada uno, y alterna quién va primero.

- Dos discos qcow2 con 1 GiB de datos cada uno, la mitad aleatorios y la otra mitad texto.
- Antes de cada incremental, 128 MiB de cambios juntos y 256 de 64 KiB repartidos por el segundo disco.
- Repositorio y copias en el mismo disco local. virtnbdbackup 2.55 con `--compress`, restic 0.20.0, libvirt 12.6.0,
  12 núcleos.

```sh
go build -o /tmp/virtkeep ./cmd/virtkeep
VIRTKEEP=/tmp/virtkeep VIRTNBDBACKUP=virtnbdbackup DATA=1024 tools/benchmark.sh DIRECTORIO RONDAS
```

`DATA` son los MiB de datos de cada disco. No usa ninguna VM del sistema.

Esta comparación se limita al almacenamiento local y a la carga descrita. Las
[pruebas manuales con NFS](COMPATIBILITY.md#versiones-probadas) midieron virtkeep con VM reales.

## Decisiones

### Tamaño de región: 4 MiB

El mismo incremental con regiones más pequeñas:

| Tamaño | CPU | Espacio que ocupa | Ficheros por TiB |
| --- | --- | --- | --- |
| **4 MiB** | 3,8–4,7 s | 264–277 MiB | 262.144 |
| 2 MiB | 3,0 s | 248 MiB | 524.288 |
| 1 MiB | 3,1–3,2 s | 211–214 MiB | 1.048.576 |

En este caso, que es el peor, 1 MiB ahorra algo más de la quinta parte del espacio. A cambio hay cuatro veces más
ficheros, y Restic los recorre todos en cada copia. Si los cambios son siempre muy dispersos, como en una base de datos,
se puede cambiar con `region_size`, para todas las VM o solo para la que lo necesite.

### Lectura en paralelo: el valor de Restic

`RESTIC_READ_CONCURRENCY` con 4, 8 y 16 ficheros a la vez no mejoró el tiempo del FULL respecto a los 2 que lee Restic
por defecto (12,8 s con 2; entre 15,0 y 19,2 s con los demás), y aumentó la memoria hasta 708 MiB.

### Staging: no con un repositorio local

Copiar antes los cambios alargó el incremental de 7,4–9,0 s a 14,2–37,2 s. Por eso `staging: auto` no lo hace si el
repositorio está en un directorio local. NFS, SMB/CIFS y FUSE se tratan como
[destinos remotos](../BACKUP_DESIGN.md#4-scratch-y-staging).
