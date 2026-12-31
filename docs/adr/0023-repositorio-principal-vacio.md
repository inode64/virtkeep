# ADR 23. Rechazar un destino principal sin valor

Aceptado el 31 de diciembre de 2026.

## Contexto

Si se comentaba el valor de `restic.repository` o todo el contenido de `restic:`, virtkeep
dejaba que Restic eligiera el repositorio del entorno. Ocurría lo mismo con `repository: ''`.
Con dos copias en ese repositorio y `retention: {last: 1}`, `consolidate -dry-run` proponía
borrar la primera aunque el destino previsto estuviera vacío.

## Decisión

Rechazar una sección `restic` nula y una clave `restic.repository` nula o vacía al cargar el YAML,
antes de invocar Restic. El mensaje de error identifica la clave sin mostrar el destino.

## Consecuencias

Para usar `RESTIC_REPOSITORY` o `RESTIC_REPOSITORY_FILE`, se omite `repository` dentro de `restic`.
Si no hay otros ajustes en esa sección, se puede omitir entera o escribir `restic: {}`.
Un destino explícito sigue teniendo prioridad sobre el entorno. Cada secundario sigue necesitando
su propio destino. El formato de las copias se conserva.
