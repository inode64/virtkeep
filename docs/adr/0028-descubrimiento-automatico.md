# ADR 28. Descubrimiento automático de máquinas virtuales por estado, nombre y etiquetas

Aceptado el 31 de diciembre de 2026.

## Contexto

Cuando un hipervisor crea o retira máquinas con frecuencia, mantener `machines` a mano puede dejar
máquinas nuevas sin copia hasta la siguiente revisión. `virtkeep` no guarda estado local ni añade
una base de datos propia, por lo que cualquier criterio de selección automática debe deducirse de
libvirt.

## Decisión

Añadir la sección opcional `discover` en el fichero de configuración. Su presencia activa el
descubrimiento automático de dominios locales de libvirt; omitirla mantiene la selección explícita.
Se rechazan tanto `discover: null` como valores nulos o patrones inválidos en sus filtros.

- `state`: `"running"` (predeterminado) selecciona solo VM activas; `"all"` incluye también las apagadas.
- `include` y `exclude`: patrones glob (`path.Match`) sobre el nombre del dominio. `exclude` y
  `exclude_machines` prevalecen siempre.
- `tags`: si no está vacía, el dominio debe llevar al menos una etiqueta coincidente. Las etiquetas
  se leen del XML del dominio sin depender de agentes:
  - elementos `<tags><tag>...</tag></tags>` bajo el espacio de nombres `https://github.com/inode64/virtkeep`
    en `<metadata>`;
  - palabras con el prefijo `virtkeep:` en `<title>` o `<description>` (por ejemplo `virtkeep:prod`).
- Las VM listadas en `machines` conservan su orden y todas sus opciones particulares (selección de
  discos, retención, `freeze`, `powered_off`, `region_size`, `staging`, `healthchecks`). Las descubiertas
  que no figuren en `machines` se añaden ordenadas por nombre con la configuración general.
- `virtkeep list -json` expone las etiquetas detectadas (`tags`) y marca como `configured` las VM
  cubiertas por `machines` o `discover`.

## Consecuencias

Las nuevas VM que cumplan el filtro entran en `backup`, `doctor`, `status`, `consolidate`, `verify`
y `replicate` sin editar la configuración. No cambia el formato de las copias ni de los checkpoints.
Con `discover` activo, las operaciones sin nombres explícitos consultan libvirt local para resolver
los dominios cubiertos.
