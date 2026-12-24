# ADR 5. Comprobar la identidad de los discos antes de reutilizar una copia

- **Estado:** aceptado
- **Fecha:** 2026-12-24

## Contexto

Una VM con dos discos puede tener una definición dañada en la que aparezca dos veces `vda` y falte `vdb`. El número
de entradas coincide, pero la VM restaurada usaría dos veces la misma imagen. También puede faltar la definición
del dominio aunque el recuento de ficheros del snapshot siga siendo el esperado.

## Decisión

El manifiesto de la versión 1 debe identificar al menos un disco y cada nombre debe ser único. Al restaurar una VM,
cada disco guardado debe aparecer una sola vez en el XML. Los discos que quedaron fuera de la copia se siguen
tratando como indica el [diseño de recuperación](../../RECOVERY_DESIGN.md#3-restaurar-una-vm).

Antes de usar un padre y durante `verify` se comprueba que la definición existe y tiene contenido. Bajo `disks/`
solo se aceptan rutas de región válidas para los discos del manifiesto. El análisis del contenido del XML se hace
al restaurar la VM, también en `verify -restore`.

## Consecuencias

El formato en disco sigue siendo el mismo. Un padre que incumpla estas reglas de manifiesto o de listado se descarta
para el incremental. Si falta la definición, todavía se puede recuperar un disco con `restore -disk` cuando el
manifiesto y las regiones de ese disco están intactos.
