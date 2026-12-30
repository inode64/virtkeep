# Rendimiento

virtkeep es más lento que virtnbdbackup en un disco local y consume más CPU. Casi todo ese coste es de Restic, que
trocea, cifra y comprime. A cambio, un FULL ocupa menos y cada copia es completa: no hay que volver a hacer un FULL ni
aplicar una cadena de incrementales para restaurar.

## Resultados

Mediana de al menos 6 copias completas y 12 incrementales de cada programa, con los mismos datos y los mismos cambios
(2026-12-24):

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

## Método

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
