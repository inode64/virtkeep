# ADR 2. Un solo binario sin CGO

- **Estado:** aceptado
- **Fecha:** 2026-12-23

## Contexto

virtkeep se instala en hipervisores con distribuciones y versiones distintas. virtnbdbackup necesita Python y sus
módulos, y las librerías oficiales de libvirt y NBD obligan a enlazar con `libvirt.so` y `libnbd.so`.

## Decisión

Compilar con `CGO_ENABLED=0`. libvirt se usa mediante `digitalocean/go-libvirt`, que habla su protocolo, y NBD mediante
`digitalocean/go-nbd`. Se admite cualquier otra librería que compile sin CGO y tenga una licencia compatible con
Apache-2.0. Restic se invoca como proceso externo, porque sus paquetes son internos.

## Consecuencias

- Se instala copiando un fichero. `TestCommandLine` comprueba que no depende de librerías compartidas.
- go-libvirt no permite interrumpir una llamada en curso: la cancelación se comprueba antes de cada una.
- go-nbd no admite uso concurrente de una conexión. Leer en paralelo exigirá abrir varias.
