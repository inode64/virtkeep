# ADR 14. Permisos de las operaciones MCP

Aceptado el 29 de diciembre de 2026.

## Contexto

Los clientes existentes usan MCP para consultar el catálogo. Otros necesitan iniciar copias, mantenimiento y
recuperaciones. Una interfaz que aceptara argumentos libres permitiría elegir un programa o leer una configuración
distinta con los permisos del servidor.

## Decisión

El servidor mantiene las consultas de solo lectura por defecto. El administrador puede activar las acciones
con `-allow-write`. Cada herramienta ofrece parámetros tipados. El servidor selecciona la orden y separa los
argumentos de las opciones. El cliente no elige ejecutables, configuración, directorio temporal ni conexión a
libvirt. La consolidación requiere `confirm: true`. La vista previa se puede consultar sin habilitar las acciones.

El administrador elige un directorio de recuperación de confianza. Cada destino de recuperación es hijo directo
de este directorio y se rechazan los enlaces simbólicos. Así se impide atravesar una imagen montada para escribir
otros datos. La restauración comparte con la CLI las comprobaciones de creación exclusiva.

## Consecuencias

Con escritura habilitada se debe confiar en el cliente tanto como en el operador de la CLI. El campo de confirmación
no autentica al usuario ni congela el estado del repositorio. MCP ejecuta el cálculo de retención al consolidar.
La navegación en primer plano dura lo que la petición, con el mismo límite de tiempo que en la CLI. Los montajes en
segundo plano se cierran por directorio según el [ADR 13](0013-montajes.md).
