# ADR 8. Asociar la configuración al historial por UUID

- **Estado:** aceptado
- **Fecha:** 2026-12-24

## Contexto

La configuración identifica una VM por su nombre actual. Cada snapshot lleva el nombre que tenía la VM al
hacer la copia. Tras renombrarla, buscar solo el nombre nuevo excluye las copias anteriores.

## Decisión

Con VM configuradas, `status`, `verify`, `replicate` y `consolidate` buscan el UUID de cada nombre en libvirt local.
La consulta funciona con la VM apagada y no lee la definición ni los discos. Si falta el dominio o no hay conexión,
el nombre debe identificar un único UUID en las copias del propio hipervisor. Si hay varios, la orden falla.

El estado cuenta las copias locales de ese UUID. El mantenimiento selecciona el grupo si su última copia es local
y usa el nombre configurado para aplicar la retención. Dos nombres configurados para el mismo UUID impiden elegir
una política sin ambigüedad, por lo que se interrumpe el mantenimiento.

Las consultas de snapshots por nombre listan todos los UUID que lo han usado. Para navegar se exige un solo
UUID y se aplica el límite de fecha a su historial completo. La búsqueda de un snapshot para navegar o verificar
requiere las etiquetas `vm` y `run`, también al indicar su identificador directamente.

## Consecuencias

Se conservan los nombres históricos de los snapshots y el formato de la configuración. Sin acceso a libvirt,
un nombre que aún no figura en el repositorio no permite reconocer la VM. Una máquina de mantenimiento sin
`machines` sigue trabajando directamente con el repositorio, sin consultar libvirt.
