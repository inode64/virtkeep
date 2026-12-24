# Instrucciones para agentes de código

## Reglas generales

- Proyecto Go para Linux, QEMU/KVM y libvirt. Módulo `github.com/inode64/virtkeep`.
- Lee primero `README.md`, `SPEC.md`, `ARCHITECTURE.md` y el diseño específico de la tarea.
- Trabaja en tareas pequeñas y en el orden de `ROADMAP.md`.
- Código idiomático, `context.Context` en las operaciones de E/S y errores envueltos con contexto.
- Antes de usar una API de libvirt, QEMU, NBD o Restic, comprueba su documentación y su firma en la versión objetivo. No
  inventes funciones ni opciones.
- Crea un ADR en `docs/adr/` para las decisiones que afecten al formato, la recuperación o la compatibilidad.

## Restricciones del proyecto

- **Un solo binario.** Debe compilar con `CGO_ENABLED=0`. No añadas dependencias con CGO ni otros ejecutables.
- libvirt mediante `digitalocean/go-libvirt` y NBD mediante `digitalocean/go-nbd`.
- No añadas dependencias sin justificarlo.
- Licencia Apache-2.0. No copies ni adaptes código de virtnbdbackup, que es GPL-3.0. Comprueba la licencia de cada
  dependencia nueva.
- virtkeep se ejecuta en el hipervisor; no añadas conexiones a hipervisores remotos.
- Sin base de datos ni ficheros de estado. Si necesitas un dato, dedúcelo de libvirt o del repositorio.

## Reglas que protegen los datos

- Una región sin cambios debe devolver siempre `EIO`. Nunca ceros ni un fichero disperso.
- No arranques Restic con el directorio de trabajo dentro del árbol FUSE: puede bloquear el proceso entero.
- Pasa siempre `--parent` en un incremental y `--force` en un FULL.
- Un código 3 de Restic es un fallo, aunque haya creado un snapshot.
- Crea el checkpoint en la misma llamada que inicia el backup.
- No borres el checkpoint anterior hasta tener el snapshot verificado.
- No toques checkpoints que no sean de virtkeep ni manipules bitmaps directamente.
- Ante la duda sobre la continuidad, haz un FULL.
- No ejecutes `restic prune` tras cada backup.
- Al consolidar, elimina primero los snapshots incompletos y conserva siempre el último completo de cada VM.
- No uses APIs internas de Restic ni escribas directamente en su repositorio.

## Calidad

- `make check` debe pasar antes de dar una tarea por terminada. `make fmt` corrige el formato.
- Ejecuta también `make test-integration` si el cambio afecta a la captura, el árbol, Restic, los checkpoints o la
  restauración, y `make test-system` si afecta además a permisos, al directorio de trabajo o al scratch.
- Las pruebas de integración corren en paralelo y el detector de carreras multiplica su memoria: compara los discos por
  su huella, sin guardar copias, y no lances más de dos suites a la vez.
- No desactives linters, amplíes exclusiones ni subas umbrales para que pase un cambio. Un `nolint` necesita el linter
  concreto y una explicación.
- Se puede usar cualquier librería que compile sin CGO y tenga una licencia compatible con Apache-2.0. `.golangci.yml`
  solo limita dónde se importan tres: go-libvirt en `internal/hypervisor`, go-nbd en `internal/capture` y go-fuse en
  `internal/regionfs` e `internal/recovery`.
- Pruebas unitarias en cada paquete, con interfaces pequeñas y datos deterministas.
- Pruebas de integración etiquetadas para lo que requiera libvirt, QEMU, FUSE o Restic reales.
- Una prueba que no se pueda ejecutar en el entorno se declara como no ejecutada; no se simula.
- Las pruebas que llaman a `backup` o `doctor` pasan siempre `-config` con un fichero propio, o aíslan la ruta por
  defecto: el del equipo puede describir VM y repositorios reales.
- `panic` solo para invariantes imposibles.

## Seguridad

- No registres contraseñas, claves, URL con credenciales ni el XML del dominio.
- Usa `exec.CommandContext` con argumentos separados; nunca un shell.
- Valida rutas, identificadores y tamaños, también los que vienen del repositorio.
- La navegación por archivos es siempre de solo lectura. Las imágenes de los invitados no son de confianza.
- El repositorio es público: no incluyas nombres de hosts, clientes, direcciones ni credenciales reales en código,
  pruebas o documentos.

## Entregables por tarea

1. Resumen de lo implementado y archivos cambiados.
2. Pruebas ejecutadas y resultado.
3. Limitaciones conocidas.
4. Siguiente paso recomendado.
