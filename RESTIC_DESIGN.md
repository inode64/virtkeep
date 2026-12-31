# Diseño del almacenamiento en Restic

## 1. Modelo de regiones

Restic compara cada fichero con el del snapshot padre. Si coinciden la ruta, el tamaño y la fecha de modificación,
reutiliza su contenido **sin abrirlo**. virtkeep aprovecha esa regla: presenta el disco completo como un árbol de
ficheros, pero solo da contenido a los que han cambiado.

```text
/vm/
  meta/
    manifest.json
    domain.xml
    nvram.fd                  # si existe
    tpm/…                     # si existe
  disks/
    vda/
      00000/00000000          # región 0
      00000/00000001          # región 1
      …
    vdb/…
```

- Todo cuelga de `vm/`, que es el punto de montaje (apartado 3). Los demás comandos lo quitan con la sintaxis
  `<snapshot>:vm` de Restic.

- El nombre del fichero es el índice de la región; el directorio agrupa 1024 regiones.
- La fecha de modificación es la de la captura en la que la región cambió por última vez. Debe ser estrictamente
  posterior a cualquiera del snapshot padre.
- La captura y los ficheros modificados comparten la misma hora de partida, tanto con staging como sin él.
  Si el reloj retrocede, se usa el primer segundo posterior a la fecha más reciente entre el snapshot padre y
  sus ficheros. Restic recibe `--time` en UTC redondeado hacia arriba. Una fecha que supere en más de una hora el
  reloj local obliga a iniciar una serie con un FULL para evitar que el catálogo aparte las copias siguientes.
- Las fechas se leen del propio snapshot padre con `restic ls --json`. No hace falta estado local para continuar.
- Las regiones sin asignar no tienen fichero y constan en el manifiesto. Una región ausente que no figure en él es un
  error, no un cero.

### Manifiesto

JSON versionado, sin una entrada por bloque: tamaño virtual y de región de cada disco, rangos de regiones ausentes,
nombre y UUID de la VM, UUID de ejecución, nombre del checkpoint, fecha, tipo de lectura, fecha de la última lectura
completa, consistencia obtenida y las partes de la VM que no se copian. La [versión 2](docs/adr/0009-manifiesto-v2.md)
añade la última congelación conseguida y el número de regiones leídas por disco. Todo se conoce antes de ejecutar Restic.

## 2. Regla crítica: una región sin cambios nunca es legible

Si Restic no usa el snapshot padre, abre todos los ficheros. Con marcadores legibles guardaría ceros y terminaría **sin
ningún error**: una copia corrupta que parece correcta.

Por eso las regiones sin cambios devuelven `EIO`. No sustituirlo por ficheros dispersos ni por permisos: root los lee
igualmente.

## 3. Invocación

```text
cd <directorio de trabajo de la VM> && restic backup vm --json --no-scan --ignore-inode \
  --parent <snapshot confirmado> --host <hipervisor> --time <hora de la captura, en UTC> \
  --tag virtkeep --tag vm=<uuid> --tag name=<nombre> --tag run=<uuid> --tag files=<n>
```

- `name` lleva el nombre de la VM codificado como en una URL, porque Restic separa las etiquetas por comas.
- Cada disco con bitmap e identidad comprobable añade una etiqueta `image-<destino>` con la
  [huella de su cadena](docs/adr/0006-continuidad-de-imagenes.md).
- `files` es el número total de ficheros que debe contener el snapshot. Se conoce antes de empezar y permite detectar
  después si está incompleto.

- En un FULL, usar `--force` en lugar de `--parent`: sin ninguno de los dos, Restic elige un padre por su cuenta.
- Directorio fijo por VM y ruta relativa para que Restic encuentre los mismos ficheros en el padre. La retención
  agrupa las copias por el UUID de la VM.
- **No arrancar Restic dentro del montaje.** Go detiene un hilo hasta que el proceso nuevo ha cambiado de directorio. Si
  ese directorio lo sirve el propio virtkeep y en ese momento empieza una recolección de basura, nadie puede responder y
  todo queda bloqueado. `TestUploadDuringGarbageCollection` lo reproduce.
- `--ignore-inode` porque los inodos de FUSE no son estables. La fecha de modificación se sigue comprobando.
- `--no-scan` y caché de atributos larga en FUSE: sin ellas, recorrer los metadatos cuesta varias veces más.
- Contraseña con `RESTIC_PASSWORD_FILE` o `RESTIC_PASSWORD_COMMAND`. No registrar el entorno ni las URL con
  credenciales.
- `RESTIC_CACHE_DIR` configurable en `restic.environment`: por defecto acaba en el directorio personal de root.

| Código de Restic | Significado | Acción |
| --- | --- | --- |
| 0 | Correcto | Verificar |
| 1 | Error, sin snapshot | Fallo |
| 3 | Lecturas fallidas, **snapshot incompleto creado** | Fallo; descartar ese snapshot |
| 10, 12 | Repositorio inexistente o contraseña incorrecta | Fallo de configuración |
| 11 | Repositorio bloqueado | Reintentar con límite de tiempo, o leer sin bloqueo (apartado 6) |

### Repositorio local rotatorio

En [rotación](docs/adr/0017-rotacion.md) se abre el directorio bajo el montaje configurado sin seguir
enlaces simbólicos ni cruzar otros montajes. Se comprueba el ID completo con
`restic --no-lock --no-cache cat config` antes de escribir en el destino. Cada proceso de Restic hereda
ese directorio como descriptor 3 y recibe `/proc/self/fd/3` en `RESTIC_REPOSITORY`, o en
`RESTIC_FROM_REPOSITORY` si se trata del origen de una réplica. Así, reutilizar la ruta de montaje
para otro disco durante una orden no redirige esa orden al disco nuevo.

## 4. Evidencia

Prototipos del 2026-12-23 con Restic 0.20.0, QEMU 10.2.3, go-fuse 2.12.1 y go-nbd 0.4.0. El de regiones
se repite con el script de [`spikes/`](spikes/README.md). El circuito completo, con libvirt, se comprueba con
`make test-integration`.

| Prueba | Resultado |
| --- | --- |
| 64 regiones de 4 MiB, 3 modificadas en 64 KiB | 3 abiertas, 61 reutilizadas, 2 MB añadidos |
| Olvidar los demás snapshots, `prune` y restaurar | Disco idéntico; `restic check` correcto |
| Sin padre, marcadores legibles | Código 0 y **contenido corrupto** |
| Sin padre, marcadores con `EIO` | Código 3 y snapshot incompleto |
| 262.144 ficheros de 2 KiB (tantos como en 1 TiB a 4 MiB), 1024 modificados | 4,6 s y unos 11 MB de metadatos nuevos |
| `restic ls --json` de esos 262.144 ficheros | 1,8 s |
| FULL y 30 incrementales de dos discos con libvirt, escribiendo durante cada captura | Discos idénticos |
| Incremental sin cambios | Cero regiones leídas |
| Etiqueta `files` frente al resumen del snapshot | 64 de 64 en FULL e incremental; 3 de 64 en uno incompleto |
| `forget --keep-daily 1`, dos copias válidas y una incompleta después | **Conserva la incompleta, borra las válidas** |
| `restic copy` a otro repositorio | Conserva las etiquetas y el resumen |
| Leer archivos de dos copias de un ext4 de 1 GiB, en local | Cada una da su versión; 2 regiones y unos 50 ms |

En la prueba de escala los ficheros eran de 2 KiB: mide el coste del número de ficheros, no el de leer 1 TiB.

### Tamaño de región

| Tamaño | Ficheros por TiB | Efecto |
| --- | --- | --- |
| 1 MiB | 1.048.576 | Menos lectura por cambio, más metadatos |
| **4 MiB** (por defecto) | 262.144 | Equilibrio |
| 16 MiB | 65.536 | Menos metadatos, más lectura por cambio disperso |

Se elige con `region_size`, y cambiarlo obliga a un FULL. Las medidas están en [`docs/PERFORMANCE.md`](docs/PERFORMANCE.md).

## 5. Verificación antes de confirmar

1. Código de salida 0.
2. Las regiones que Restic ha abierto son exactamente las que había que leer.
3. En un incremental, el resumen JSON cuadra: ficheros modificados, nuevos y reutilizados suman los esperados.

Después, cualquier máquina puede comprobar el recuento sin estado local. La etiqueta `files` debe coincidir con
`summary.total_files_processed` de `restic snapshots --json`. El mínimo son dos ficheros, el manifiesto y la definición
del dominio, incluso si todos los discos están vacíos. Antes de usarlo como padre, se comprueba además
`restic ls --json` contra su manifiesto; es la misma lectura que da las fechas de las regiones. Antes de montar o
restaurar se comprueba la estructura y al restaurar se vuelven a comprobar las regiones mientras se escriben.

Si una clave tiene [valores contradictorios](docs/adr/0027-etiquetas-contradictorias.md), se descartan
todos sus valores. Por ejemplo, con `files=3` y `files=4` el resultado es `unknown` en cualquier orden.
La consolidación conserva el punto y la réplica lo omite. Si se contradicen `vm` o `run`, el punto queda
fuera del historial de cada VM. Se puede localizar con `virtkeep snapshots -json -only-errors` sin filtros
de máquina ni `-latest`.

Un snapshot incompleto queda fuera de la selección automática y nunca sirve de padre. Solo se admite
para diagnóstico y rescate explícito por ID según el [ADR 16](docs/adr/0016-rescate.md).

`inspect` e `inspect_snapshot` contrastan el UUID y la ejecución del manifiesto con las etiquetas
`vm` y `run` del snapshot. Una discrepancia detiene la consulta. La inspección ordinaria solo lee el
manifiesto tras resolver el ID. Con `-allow-incomplete` también se comprueban el listado y los tamaños
de las regiones. La prueba de restauración con `verify -snapshot ID -restore` lee los datos.

**Repositorio dañado.** `restic repair snapshots` quita de los snapshots lo que se ha perdido, pero les deja las etiquetas
y el resumen: `status` los sigue contando como completos, y es `virtkeep verify` quien dice que les faltan datos. La
copia siguiente de esas VM es un FULL, que vuelve a guardar lo que falte.

## 6. Repositorios locales y remotos

`virtkeep backup` se ejecuta en el hipervisor y admite cualquier backend de Restic. El mantenimiento y la
recuperación pueden ejecutarse en otro equipo con acceso al repositorio.

| Destino | Notas |
| --- | --- |
| Disco del hipervisor | Si se pierde el equipo se pueden perder también las copias |
| Montaje de red | NFS, SMB/CIFS y FUSE se tratan como remotos al decidir el staging |
| REST server | Recomendado en remoto: admite modo de solo añadir y no necesita más binarios |
| S3 y compatibles | Integrado en Restic; proteger el borrado con las políticas del proveedor |
| SFTP | Necesita el cliente `ssh`; sin modo de solo añadir |
| rclone | Necesita otro binario |

Límites de subida y bajada mediante las opciones de Restic. Si el remoto falla, la copia falla y el siguiente
incremental recoge los cambios. Restic no falla enseguida: con el servidor caído, `restic snapshots` 0.20.0 reintentó
durante 14 minutos. El límite de tiempo lo pone virtkeep.

**Compartir repositorio.** Varios hipervisores en el mismo repositorio deduplican entre sí, pero cualquiera con la
contraseña puede leer las copias de los demás. Por defecto, un repositorio por hipervisor.

### Bloqueos

`restic check`, `forget` y `prune` necesitan el repositorio en exclusiva, a veces durante horas. Mientras tanto:

| Órdenes | Qué hacen |
| --- | --- |
| `snapshots`, `status`, `inspect`, `consolidate -dry-run` y las consultas MCP | Leen con `--no-lock`, sin esperar |
| `doctor` | Da por bueno el repositorio, porque Restic lo abre antes de mirar los bloqueos, y muestra el que hay |
| `restore` y `browse` | Avisan y esperan hasta media hora |
| `mount` | Espera hasta media hora sin avisar, porque el proceso que espera está en segundo plano |
| `backup`, también con `-dry-run`, `verify`, `replicate` y `consolidate` | Esperan hasta media hora |

Las consultas MCP `preview_backup` y `doctor` son la excepción: hacen lo mismo que `backup -dry-run` y `doctor`.

Leer sin bloqueo es seguro aunque a la vez se borren copias. Restic identifica cada dato por su hash y lo comprueba al
leerlo: si `prune` borra algo que hacía falta, la orden falla, pero nunca da otro contenido. La lista de copias puede ser
la de mitad de un `forget`, que ya no tiene algunas de las que sobraban.

Las que leen una copia entera sí usan el bloqueo, porque impide que alguien la borre a la mitad. Sin él, un `prune`
deja una sesión de `browse` abierta sin datos: cada lectura da un error de entrada y salida.

También lo usa `doctor` cuando el repositorio está libre: es un fichero, y así comprueba que se puede escribir en él.

Un proceso que termina de golpe deja su bloqueo, y esperar no sirve de nada. Por eso `doctor`, `restore` y `browse`
muestran de quién es y su antigüedad. Un proceso vivo lo renueva cada 5 minutos: si tiene más de 30, o es de un proceso
de este equipo que ya no existe, `restic unlock` lo quita. `verify` y `consolidate` lo hacen al empezar.

## 7. Solo añadir

Con un repositorio de solo añadir, el hipervisor puede crear snapshots pero no borrarlos. Entonces:

- `virtkeep consolidate` se ejecuta en otra máquina, con otras credenciales y sin `machines` en su configuración. No
  necesita libvirt.
- Un snapshot incompleto no se puede borrar desde el hipervisor: queda identificado por la etiqueta `files` y lo elimina
  la consolidación.
- La máquina de mantenimiento debe revisar los snapshots antes de aplicar la retención: un atacante podría añadir
  snapshots falsos para desplazar a los buenos.

## 8. Replicación

`virtkeep replicate` copia a los repositorios de `secondaries` lo que les falte, con `restic copy`. Se programa aparte de
las copias y puede ejecutarse sin acceso al hipervisor. Con `-secondary NOMBRE` copia únicamente al secundario elegido
manteniendo siempre el principal como origen.

Para trabajar sin secundarios, omite la clave o escribe `secondaries: {}`. Dejar únicamente comentarios
bajo `secondaries:` produce un valor nulo y detiene la orden antes de abrir el repositorio
([ADR 22](docs/adr/0022-secundarios-nulos.md)). `virtkeep repositories -json` muestra el valor efectivo
de `protect_pending` de cada destino sin conectarse a él. Para consultar las copias que ya recibió un
secundario, usa `virtkeep snapshots -secondary NOMBRE`.

Si el principal rota, solo se puede replicar desde el disco presente. Para reunir todas las copias en
un secundario hay que replicar antes de cada intercambio y comprobar el resultado. Una copia más reciente
del otro disco en el secundario puede dejar fuera puntos anteriores pendientes del primero.

- Solo se copian snapshots completos, de uno en uno y empezando por el más antiguo de cada VM.
- Cada secundario marca el avance de una VM con su última copia completa que tenga etiqueta `run`. Una copia
  incompleta no adelanta esa fecha. Se omiten las fechas que superan en más de una hora el reloj local.
- Se copian las ejecuciones que faltan desde esa fecha, incluida la misma fecha y hora si el `run` es distinto.
  Si la retención del secundario borró una de varias copias empatadas en la última fecha, puede volver a recibirla.
  Las anteriores a esa fecha no se vuelven a copiar. Por eso, si una falla, las siguientes de esa VM esperan a la
  próxima vez.
- Un secundario que no responde no impide copiar a los demás, y se informa al terminar.
- Lo que un secundario no define (contraseña, variables, límites) es como en el principal. Con `upload_limit: 0` no
  tiene límite aunque el principal sí.
- Las VM se eligen como al consolidar (apartado 9): en otro equipo hay que usar una configuración sin `machines` o decir
  los nombres.

Para poder deduplicar entre las copias replicadas y las que se guarden directamente, crea el secundario con los
parámetros de troceado del principal. Restic necesita la contraseña de ambos repositorios. Con los nombres del
[ejemplo](examples/virtkeep.yaml) y una contraseña propia para `usb`, la inicialización se hace una sola vez.

```sh
restic init --repo /mnt/usb/virtkeep --password-file /etc/virtkeep/usb-password \
  --from-repo rest:https://backup.example.org/web01/ --from-password-file /etc/virtkeep/password \
  --copy-chunker-params
```

En ese caso, activa también `password_file` en `secondaries.usb` antes de ejecutar `virtkeep replicate`.
`snapshots`, `inspect`, `status`, `browse`, `mount`, `restore`, `verify`, `consolidate` y `prune` admiten
`-secondary NOMBRE` para trabajar con un secundario. Para elegir el principal, omite la opción. Un nombre vacío
es un error. La retención no se aplica allí hasta que se ejecuta `virtkeep consolidate -secondary NOMBRE`.

Límites de `restic copy`:

- Accede a los dos repositorios con las mismas variables: no pueden necesitar credenciales distintas del mismo tipo, como
  dos cuentas de S3.
- Con un principal remoto, copiar desde el hipervisor obliga a descargar los datos. Es mejor ejecutarlo junto al
  almacenamiento.
- No conserva la referencia al snapshot padre. Una copia incremental se reconoce en el secundario porque su resumen, que
  sí se conserva, cuenta ficheros modificados o reutilizados.

## 9. Consolidación y mantenimiento

Cada snapshot ya es un FULL sintético. `virtkeep consolidate` borra puntos del repositorio en este orden.

1. Quitar los bloqueos de procesos que ya no existen (`restic unlock`).
2. Elegir qué sobra. La retención se calcula en virtkeep y no con `restic forget --keep-*`, porque Restic no distingue
   los snapshots incompletos y puede conservar uno a costa de las copias válidas (apartado 4). Además `run` es distinta
   en cada copia, así que al agrupar por etiquetas cada una formaría su propio grupo.
3. Borrar por identificador los incompletos y los que sobran, hasta mil en cada `restic forget`: el sistema limita los
   argumentos de un programa.
4. Liberar el espacio con `restic prune`. Bloquea el repositorio y es lo más costoso: con `-prune=false` se deja para
   otro momento y se ejecuta después por separado con `virtkeep prune` (con `-secondary` opcional).

Reglas:

- `last` cuenta copias completas, incluso si varias tienen la misma fecha y hora. Las demás reglas (`hourly`, `daily`,
  `weekly`, `monthly`, `yearly`) conservan la última copia completa de cada periodo, en hora local. Solo cuentan los
  periodos con alguna copia completa. Una VM que lleva meses apagada no pierde sus copias.
- Basta con que una regla conserve una copia. Si alguna VM seleccionada carece de política propia y tampoco hay
  retención general, la orden falla antes de borrar nada.
- En el principal, conservar también las copias pendientes de replicación a cada secundario protegido.
  Todos lo están por defecto. Con `protect_pending: false` se omite su consulta, incluso conectado, y se acepta que
  la retención del principal pueda borrar copias antes de replicarlas.
  Se aplica el mismo criterio de fecha y ejecución que en [replicación](#8-replicación). Si el secundario ya avanzó
  y su propia retención eliminó puntos anteriores, esos puntos siguen sujetos a la retención del principal.
  Un fallo al consultar un destino interrumpe la orden antes de borrar. La simulación hace las mismas consultas.
  Con `-secondary` solo se aplica la retención del destino elegido.
- Conservar siempre el último snapshot completo de cada VM: es el padre del siguiente incremental. Si falta, el
  siguiente será un FULL.
- Solo se borra como incompleto el snapshot al que con seguridad le faltan ficheros. Si otro programa cambió sus
  etiquetas y no se puede saber, se conserva.
- `keep_incomplete` reserva un plazo de rescate desde la fecha de la copia parcial. Por defecto vale `0s`.
  Un plazo positivo requiere al menos una regla de cantidad positiva. Si falta la fecha se conserva la
  parcial durante una política con plazo. Las parciales nunca consumen cupo de copias completas y las
  caducadas van al principio de la lista de borrado.
- Con VM en la configuración, solo se tocan esas, y solo si su última copia la hizo este hipervisor. Si no hay ninguna,
  por ejemplo porque el nombre del equipo es otro, es un fallo. Sin VM en la configuración, por ejemplo en una máquina de
  mantenimiento, se aplica a todas. Para ello se omite `machines` o se escribe `machines: []`.
  Un [valor nulo](docs/adr/0018-seleccion-nula.md) detiene la orden antes de abrir el repositorio.
- La política se elige con el nombre configurado y se aplica al historial del UUID, incluidos los puntos con nombres
  anteriores. Si libvirt no proporciona el UUID, se busca el nombre entre las copias de este hipervisor. Si pertenece
  a varios UUID o dos nombres configurados eligen la misma VM, la orden falla antes de borrar.
- Con nombres en la orden, se aplica a esas VM sean de quien sean. Si dos tienen el mismo nombre hay que usar su UUID.
  La selección reconoce el nombre local configurado, el del último punto y el UUID. Aunque se indiquen varios
  de ellos, la política se aplica una sola vez por historial.
  La política propia solo se aplica al UUID configurado en este hipervisor. Los demás usan la retención general.
- Con `retention: {}` en una VM no se borra nada de ella. Sin ningún valor es un error, no la retención general.
- Cada regla declarada necesita un valor en la política general y en las de cada VM. Una cantidad o un plazo
  nulo detiene la orden antes de abrir el repositorio ([ADR 20](docs/adr/0020-valores-de-retencion.md)).
- El catálogo coloca las copias adelantadas más de una hora al reloj antes de las demás. Así se evita que
  oculten copias posteriores en `status` y `restore`. `replicate` omite esas copias mientras dure el desfase.
- No hay que cuidar las copias en curso: `forget` y `prune` necesitan el repositorio en exclusiva. Copias y
  mantenimiento se esperan hasta media hora. Aun así, conviene no lanzarlos a la vez: una copia que espera para subir
  mantiene abierto el job de la VM.
- `-dry-run` muestra lo que se borraría.

### Comprobaciones

`virtkeep verify` se programa aparte, por ejemplo una vez por semana. Selecciona las VM como al consolidar.

1. `restic check` comprueba su estructura. Con `-read 5%` lee además esa parte de los datos, elegida al azar; con
   `-read 1/7`, `2/7`… cada día una distinta, para leerlo todo en una semana.
2. En la última copia completa de cada VM, comprobar que existe `meta/domain.xml` y tiene contenido, y que bajo
   `disks/` están exactamente las regiones del manifiesto con sus rutas y tamaños. Estas mismas comprobaciones se
   hacen antes de reutilizar un snapshot como padre.
3. Con `-restore`, una prueba de restauración (ver [`RECOVERY_DESIGN.md`](RECOVERY_DESIGN.md)).

Con `-all` se revisan todas las copias completas de las VM seleccionadas, de la más reciente a la más antigua.
Si falla una se continúa con las demás y la orden devuelve un error. Con `-snapshot ID` se elige una sola copia
completa por su identificador o un prefijo único de al menos ocho caracteres en el repositorio elegido.
Esta opción prescinde de la lista de VM de la configuración y es incompatible con nombres de VM y con `-all`.
En ambos casos se mantiene la comprobación general del repositorio y se admite `-secondary`.

Sin nombres ni `-snapshot`, se enumeran por orden de configuración las VM sin copias de este hipervisor.
Si una VM seleccionada solo tiene copias incompletas, la verificación también falla.
En ambos casos se comprueban las demás VM seleccionadas.

`restic check` bloquea el repositorio en exclusiva: mientras lee, las copias esperan. Con muchos datos conviene leer una
parte pequeña cada vez. El [apartado 6](#bloqueos) dice qué hacen las demás órdenes.
