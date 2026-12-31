# ADR 26. Contar una sola vez cada VM configurada al consultar el estado

Aceptado el 31 de diciembre de 2026.

## Contexto

Después de renombrar una VM, el nombre anterior y el actual pueden seguir en `machines`. Ambos pueden
resolver al mismo UUID mediante libvirt y las copias locales. En ese caso, `status` y `get_status`
mostraban el mismo snapshot como última copia de dos máquinas y podían dar ambas por protegidas.

## Decisión

Aplicar también al estado la comprobación de identidad del [ADR 8](0008-identidad-de-vm.md).
Si dos nombres configurados resuelven al mismo UUID local, indicar los dos nombres y el UUID y detener
la consulta antes de calcular la antigüedad. Varias máquinas cuyo UUID se desconoce siguen teniendo
cada una su propio estado `never`.

## Consecuencias

`status` termina con código 1 y deja vacía la salida estándar ante este conflicto, también con `-json`.
`-notify` comunica el fallo por los canales configurados y `get_status` devuelve un error de herramienta.
Para recuperar el seguimiento basta con dejar el nombre actual en `machines`. Se conservan las copias
anteriores y la consulta de todo el repositorio sin máquinas configuradas.
