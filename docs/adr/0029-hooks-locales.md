# ADR 29. Hooks locales pre y post-backup sin intérprete de órdenes

Aceptado el 31 de diciembre de 2026.

## Contexto

Algunos entornos necesitan ejecutar un programa local en el hipervisor justo antes y después de la
copia de una VM (por ejemplo, para coordinar el quiesce de una base de datos o una notificación
operativa personalizada). Ejecutar comandos mediante un shell ampliaría la superficie de ataque y
exponer las variables `RESTIC_*` filtraría credenciales del repositorio a scripts auxiliares.

## Decisión

Añadir `hooks.pre` y `hooks.post` en `backup` (por defecto) y en cada entrada de `machines`
(heredando el que no se redefina). Cada hook declara `command` como lista de argumentos y un
`timeout` opcional (5 minutos por defecto).

- El ejecutable (`command[0]`) debe ser una ruta absoluta y se invoca directamente mediante
  `exec.CommandContext`, nunca mediante un shell.
- Las variables con prefijo `RESTIC_` se eliminan del entorno del hook. Se pasan solo metadatos
  de la ejecución (`VIRTKEEP_HOOK`, `VIRTKEEP_MACHINE`, `VIRTKEEP_UUID`, `VIRTKEEP_RUN`, y en
  `post` además `VIRTKEEP_RESULT`, `VIRTKEEP_SNAPSHOT` y `VIRTKEEP_FULL`).
- `pre` corre justo antes de congelar la VM e iniciar `DomainBackupBegin`; si falla, el intento
  termina sin crear checkpoint ni capturar la VM.
- Si `pre` tuvo éxito (o no había `pre`), `post` se ejecuta siempre al terminar el intento, con un
  contexto independiente de la cancelación, incluso si la copia falló, para no dejar una aplicación
  bloqueada. Un fallo de `post` hace fallar la copia y evita reintentos silenciosos.
- `doctor` comprueba que el ejecutable exista y sea ejecutable sin lanzarlo; `backup -dry-run`
  informa de los hooks configurados sin ejecutarlos.

## Consecuencias

Se pueden coordinar aplicaciones locales sin comprometer la regla de no usar shell ni filtrar
contraseñas de Restic. El formato del repositorio y las copias existentes no cambian.
