# ADR 13. Control de los montajes de recuperación

Aceptado el 29 de diciembre de 2026.

## Contexto

Una consulta puede durar horas. Queremos recuperar la terminal y poder cerrar la sesión sin conocer el PID
ni instalar un servicio. Desmontar una ruta proporcionada por el cliente podría afectar a un montaje ajeno.

## Decisión

`browse` mantiene el primer plano. `mount` inicia otra instancia del mismo binario y espera a que estén
disponibles los archivos o las imágenes. Ambas modalidades mantienen el límite de tiempo y la solo lectura.

Cada sesión escucha en un socket Unix dentro del directorio temporal privado que ya usa para los montajes.
El nombre del socket identifica el espacio de nombres de montaje. El cliente consulta los directorios privados
de su usuario en el mismo directorio temporal. Pide el cierre solo por la conexión donde ha identificado la ruta.
El proceso propietario desmonta las capas en orden inverso y confirma el cierre tras retirar el directorio de trabajo.

## Consecuencias

No se conservan ficheros de estado. Los montajes de versiones anteriores se cierran como antes. El cierre
forzado de un proceso puede dejar un socket sin servicio, que se omite al listar. Se mantienen el formato de
las copias y el requisito de un solo binario.
