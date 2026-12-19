# Réplicas de bases de datos

Estado: propuesta · 2026-12-17 · Repos: agent, api, lite

## 1. Qué es

Una función del panel para que cualquier usuario mantenga una **copia viva** de una base de datos suelta en
otro nodo, y que con el tiempo AutoHost cambie a esa copia cuando el principal caiga y vuelva atrás cuando
regrese.

"Base de datos suelta" es un contenedor de base de datos que no forma parte del compose de otra app: un
Postgres instalado desde el marketplace o levantado a mano. Las bases de datos dentro de una app (el Postgres
del compose de Nextcloud) quedan fuera: replicar solo la base de datos no sirve si la app no puede arrancar en
el otro nodo.

Se hace por etapas. Este documento diseña en detalle la **etapa 1** y deja el resto como dirección.

| Etapa | Qué |
|---|---|
| **1** | **Crear y eliminar una réplica de Postgres, ver su estado y su retraso, y promoverla a mano** |
| 2 | Heartbeat y failover automático, con doble confirmación y fencing |
| 3 | Reincorporar el antiguo principal como réplica; cambio planificado y failback (automático opcional) |
| 4 | Dirección estable para los clientes (cadena multi-host, DNS en la VPN o proxy) |
| 5 | MySQL/MariaDB y Redis |
| Después | Usarlo para la propia base de datos de AutoHost, y la parte de Cloudflare Tunnel |

## 2. Conceptos

- **Grupo de replicación** (`db_replication_groups`): un contenedor principal y su réplica en otro nodo,
  con un motor (`postgres`) y un modo (`async` o `sync`). En la etapa 1 el principal y la réplica son
  columnas del grupo; varias réplicas pedirían separarlos en una tabla de miembros.
- `db_replication_jobs` dice a qué grupo y paso pertenece cada job, para avanzar con sus resultados.
- El grupo es del usuario que lo crea, como los demás recursos de usuario (filtrado por `user_id`).

Se llama "grupo de replicación" y no "cluster" para no confundirlo con los clusters de Docker Swarm que ya
existen (`/v1/clusters`).

## 3. Etapa 1: alcance

Dentro:

- Postgres 13 o posterior en un contenedor con la imagen oficial (`postgres:*`) o compatible.
- Elegir el contenedor principal en un nodo y el nodo réplica; AutoHost comprueba los requisitos, prepara el
  principal, crea la réplica y la deja en marcha.
- Modo asíncrono por defecto, síncrono opcional.
- Ver estado y retraso, promover la réplica a mano y eliminar la réplica.

Fuera (etapas posteriores):

- Detección de caídas y failover automático.
- Reincorporar el antiguo principal y volver atrás.
- Que las apps sigan a la base de datos tras una promoción: la etapa 1 da las direcciones de los dos miembros,
  nada más.

## 4. Requisitos que se comprueban antes de empezar

Los comprueba un job de inspección en los dos nodos; si alguno falla, el panel dice cuál y por qué, y no se
toca nada.

| Requisito | Por qué |
|---|---|
| Los dos nodos online y con IP de VPN | La replicación va por la VPN |
| La misma arquitectura en los dos nodos | Los ficheros de datos de Postgres no son portables entre arm64 y amd64 |
| La imagen existe para la arquitectura del nodo réplica | Se usa la misma imagen, por digest, que el principal |
| Postgres 13 o posterior | `max_slot_wal_keep_size` (13), además de `standby.signal` y `pg_promote()` (12) |
| `wal_level` es `replica` o `logical`, `max_wal_senders` y `max_replication_slots` mayores que 0 | Son los valores por defecto; cambiarlos exige reiniciar el principal, y en la etapa 1 no se reinicia nunca |
| El principal no es ya miembro de otro grupo | Un contenedor, un grupo |
| En el nodo réplica no existe el nombre del contenedor ni del volumen que se van a crear | No pisar nada |
| Espacio libre en el nodo réplica mayor que el tamaño de la base de datos más un margen | `pg_basebackup` copia todo |

## 5. Cómo se monta

### 5.1 Inspección (`db.inspect`, agente)

Para el contenedor elegido devuelve: imagen y digest, `PGDATA` y su punto de montaje, el usuario
administrador (`POSTGRES_USER`), los puertos publicados, las redes de Docker, la versión de Postgres
(`SHOW server_version_num`), `wal_level`, `max_wal_senders`, `max_replication_slots`, el tamaño de la base de
datos y la arquitectura del nodo.

El agente habla con Postgres con `docker exec <contenedor> psql -U <POSTGRES_USER>` por el socket local, que en
la imagen oficial no pide contraseña. AutoHost no necesita ni guarda la contraseña del administrador.

### 5.2 Llegar al principal desde la réplica

La réplica necesita una conexión TCP al principal por la VPN:

- Si el contenedor ya publica 5432 en todas las interfaces o en la IP de VPN del nodo, se usa directamente.
- Si no, el agente levanta en el nodo principal un **relay** pequeño
  (`autohost-dbrelay-<grupo>`, imagen `alpine/socat`): se une a la red del contenedor y publica un puerto
  **solo en la IP de VPN** del nodo. Así no hay que recrear el contenedor del usuario.

En los dos casos `pg_hba.conf` solo admite conexiones de replicación del usuario de replicación, con
contraseña `scram-sha-256`, desde el origen que corresponde: la IP de VPN de la réplica en el primer caso, la
IP del relay en el segundo.

### 5.3 Preparar el principal (`db.replication.prepare`, agente)

Todo en caliente, sin reiniciar:

1. `CREATE ROLE autohost_replicator WITH REPLICATION LOGIN PASSWORD '…'` (si ya existe, solo cambia la
   contraseña). La contraseña la genera la API, la guarda cifrada con `secretbox` y la manda en el job.
2. Añadir a `pg_hba.conf` una línea marcada:
   `host replication autohost_replicator <origen>/32 scram-sha-256  # autohost:<grupo>`
3. `SELECT pg_create_physical_replication_slot('autohost_<grupo>')`.
4. `ALTER SYSTEM SET max_slot_wal_keep_size = '<límite>'` (por defecto 2 GB, configurable): sin límite, una
   réplica caída días llenaría el disco del principal con WAL retenido.
5. Modo `sync`: `ALTER SYSTEM SET synchronous_standby_names = 'autohost_<grupo>'`.
6. `SELECT pg_reload_conf()`.

### 5.4 Crear la réplica (`db.replica.create`, agente)

1. Descargar la imagen del principal por digest.
2. Crear el volumen `autohost-dbreplica-<grupo>` y dejarlo a nombre del usuario `postgres` de la imagen.
3. `pg_basebackup` con un contenedor temporal de esa imagen: `-h <principal> -U autohost_replicator -S
   autohost_<grupo> -X stream -R -c fast -D <PGDATA>`. `-R` escribe `standby.signal` y `primary_conninfo`,
   con `application_name=autohost_<grupo>` para que el modo síncrono la reconozca.
4. Arrancar el contenedor réplica `<contenedor>-replica`, con la misma imagen, el mismo `PGDATA`, el volumen
   nuevo, `restart: unless-stopped` y las etiquetas `autohost.dbreplica.group=<grupo>` y
   `autohost.dbreplica.role=replica`.
5. Si el usuario lo pide, publicar 5432 de la réplica en la IP de VPN de su nodo (lecturas, solo VPN).

Si algo falla, se deshace lo creado: contenedor, volumen y, en el principal, el slot y la línea de
`pg_hba.conf`. El rol de replicación se borra solo si ningún otro grupo lo usa.

Lo que no viaja: los ficheros de configuración montados desde fuera de `PGDATA` (un `postgresql.conf` por bind
mount) y las extensiones instaladas fuera de la imagen. La inspección lo detecta y el panel lo avisa.

### 5.5 Seguimiento (`db.replication.status`, agente)

- En el principal: `pg_stat_replication` (estado, LSN enviado y reproducido, `replay_lag`) y
  `pg_replication_slots` (si el slot sigue válido y cuánto WAL retiene).
- En la réplica: `pg_is_in_recovery()` y `pg_stat_wal_receiver`.

La API lo pide cada minuto para los grupos activos y al abrir el panel, guarda el último estado y publica un
evento `db_replication.updated`. Estados del grupo:

| Estado | Significa |
|---|---|
| `provisioning` | Montándose |
| `streaming` | La réplica recibe y aplica WAL |
| `lagging` | Retraso por encima del umbral (por defecto 60 s) |
| `broken` | La réplica no está conectada, o el slot se invalidó por superar el límite de WAL; hay que recrearla |
| `promoted` | La réplica se promovió a mano y el grupo queda separado (5.6) |
| `failed` | El montaje falló; detalle en el job |

En la etapa 1 los estados solo se muestran; avisar por Telegram cuando pase a `lagging` o `broken` es
barato y puede entrar si da tiempo.

### 5.6 Promover a mano (`db.replica.promote`, agente)

Para cuando el principal se pierda o haya que cambiar de nodo:

1. El panel avisa: el antiguo principal **no** debe volver a recibir escrituras; si sigue vivo, se ofrece
   pararlo primero.
2. `SELECT pg_promote()` en la réplica. Pasa a ser una base de datos normal de lectura y escritura.
3. El grupo pasa a `promoted`: la réplica es ahora un contenedor independiente. Si el antiguo principal
   responde, se borran su slot y su línea de `pg_hba.conf`.

La guarda de `db.replica.promote` es que el contenedor sea un standby con `primary_slot_name` igual al slot
del grupo, no sus etiquetas: tras un cambio de papeles la réplica es el contenedor original del usuario. Al
promover se quita `synchronous_standby_names` si apunta al grupo: la copia de un principal síncrono lo hereda
y esperaría en cada commit a una réplica que no tiene.

Reincorporar el antiguo principal como réplica del nuevo tras una pérdida es la etapa 3; el cambio planificado
de papeles, con los dos vivos, está en 5.8.

### 5.8 Cambiar los papeles (switchover planificado)

Intercambia principal y réplica sin volver a copiar los datos, y se puede repetir en los dos sentidos. Solo
desde `streaming` y con los dos nodos conectados. El grupo pasa a `switching` con estos pasos:

1. `checking`: `db.inspect` de la réplica. Su nodo tiene que poder publicarla como principal (puerto publicado
   en la VPN, o una red definida por el usuario para el relay). `db.replica.create` mete la réplica en la red
   `autohost-dbnet-<grupo>` para que siempre se pueda, y `db.replica.remove` la borra.
2. `stopping`: `db.switchover.stop` en el principal. Comprueba que es el principal del grupo y que la réplica
   está en `streaming`, hace `CHECKPOINT` y lo para con `docker stop -t 120` (parada rápida: manda el último
   WAL a la réplica antes de salir). Lee con `pg_controldata` que quedó `shut down` y la posición de su último
   checkpoint, que es el final de su WAL. Si algo falla una vez parado, lo arranca de nuevo.
3. `promoting`: `db.switchover.promote` en la réplica. Espera hasta 60 s a que `pg_last_wal_replay_lsn()` pase
   de esa posición (entonces tiene todo lo que tenía el principal) y promueve. Si no llega, no promueve y lo
   dice en la salida; la API arranca el principal (`db.switchover.restart`) y el grupo sigue en `streaming`
   con un error.
4. `preparing`: `db.replication.prepare` en la réplica promovida, como con cualquier principal: rol, regla de
   `pg_hba.conf`, slot, límite de WAL y modo síncrono. Al terminar, la API intercambia en el grupo nodos y
   contenedores, guarda la nueva dirección y relay, y cambia `switched`.
5. `following`: `db.switchover.follow` en el antiguo principal, parado. En un contenedor auxiliar de su imagen
   sobre sus volúmenes comprueba que está `shut down` y que su `pg_hba.conf` tiene la regla del grupo, escribe
   `standby.signal` y `primary_conninfo`/`primary_slot_name` en `postgresql.auto.conf` (la contraseña va por
   el entorno, no en la línea de órdenes) y quita `synchronous_standby_names`. Borra su relay, arranca como
   standby y borra el slot que le quedaba de principal. Su WAL acaba justo donde empieza el nuevo timeline
   del otro, así que sigue sin `pg_rewind`.

Si algo falla antes de promover, todo vuelve a como estaba. Si falla después, el grupo queda `broken` con el
error: arrancar el antiguo principal tal cual dejaría dos copias de escritura. Si el seguimiento falla en modo
síncrono, el nuevo principal deja de esperar (`auto_async`). Un grupo con `switched` no se puede eliminar
(409): la eliminación borra la copia que creó el grupo, que ahora es el principal. Hay que volver a cambiar
los papeles o promover la réplica.

Las escrituras se paran unos segundos, del paso 2 al 3, y las aplicaciones tienen que conectarse después al
nuevo principal; eso es la etapa 4.

Las tres cosas de las que depende se probaron con Docker antes de escribirlo:
- la parada rápida manda el WAL final al standby;
- un slot físico se puede borrar en un standby;
- el antiguo principal sigue el nuevo timeline tras una parada limpia.

### 5.7 Eliminar la réplica

1. Parar y borrar el contenedor réplica (y el relay si lo hay).
2. En el principal: borrar el slot y la línea de `pg_hba.conf`, quitar `synchronous_standby_names` si era
   síncrona (si no, el principal se quedaría bloqueado esperando a una réplica que ya no existe) y recargar.
3. Borrar el volumen de la réplica solo si el usuario lo marca.

## 6. Modo síncrono

- `async` (por defecto): el principal no espera; al perderlo se pierden los segundos de retraso.
- `sync`: cada `COMMIT` espera a que la réplica lo confirme; no se pierde nada, pero si la réplica cae o se
  corta la VPN, **el principal deja de poder escribir**.

El panel lo explica al elegirlo. Como salida, la etapa 1 incluye la acción "pasar a asíncrono", que quita
`synchronous_standby_names` en el principal, y AutoHost la ejecuta solo al pasar el grupo a `broken` en modo
síncrono, avisando al usuario. Sin eso, una réplica caída tumbaría la base de datos principal.

## 7. Seguridad y permisos

- Crear exige `terminal:exec` en los **dos** nodos: copia la base de datos entera a otro nodo y cambia quién
  puede conectarse al principal, lo que equivale a leerla desde una shell. Promover, pasar a asíncrono y
  eliminar exigen `containers:deploy` en los dos; leer, `containers:read` en los dos. Además el grupo es de
  quien lo creó: el de otro usuario es 404.
- El rol de replicación no puede leer tablas ni conectarse a bases de datos: solo replicar.
- La replicación solo va por la VPN: el relay publica únicamente en la IP de VPN y `pg_hba.conf` solo admite
  el origen concreto.
- La contraseña de replicación se guarda cifrada (`secretbox`, `SECRETS_ENCRYPTION_KEY`) y no se devuelve
  nunca en la API. En la réplica queda en su `postgresql.auto.conf`, dentro de su volumen. El principal solo
  recibe el verificador SCRAM. Los parámetros de los jobs se pueden leer con `jobs:read`, así que el job
  `db.replica.create` se guarda con la contraseña tachada y solo la lleva el envío al agente; si se reenvía
  desde la base de datos, falla la autenticación sin exponer nada.
- Los jobs de base de datos solo los lanza la API (como `app.export`): no son despachables por usuarios en
  `POST /jobs`.

## 8. API

Rutas de usuario (no de nodo, porque un grupo abarca dos nodos; el handler comprueba los permisos en cada
uno):

| Método y ruta | Qué |
|---|---|
| `POST /v1/db-replication/groups` | Crea el grupo y lanza el montaje: `{node_id, container, replica_node_id, mode, publish_replica, wal_keep_limit}` |
| `GET /v1/db-replication/groups` | Grupos del usuario con su último estado |
| `GET /v1/db-replication/groups/{id}` | Detalle y estado |
| `POST /v1/db-replication/groups/{id}/promote` | Promueve la réplica |
| `POST /v1/db-replication/groups/{id}/async` | Pasa a modo asíncrono |
| `POST /v1/db-replication/groups/{id}/switch` | Intercambia principal y réplica (5.8) |
| `DELETE /v1/db-replication/groups/{id}` | Elimina la réplica (`?delete_volume=true`) |

El montaje es una secuencia de jobs como la de las migraciones, que avanza con sus resultados (`OnJobResult`):
`checking` (`db.inspect` en el principal y `db.replica.check` en la réplica, a la vez), `preparing`
(`db.replication.prepare`) y `copying` (`db.replica.create`). La API no espera jobs de forma síncrona, así que
no hay un endpoint de inspección previo: los requisitos se comprueban en el primer paso y, si falta alguno, el
grupo queda `failed` con la lista. Cada cambio se anuncia con el evento `db_replication.updated` a los dos
nodos. El scheduler pide el estado de cada grupo cada dos minutos y da por fallidos los grupos sin noticias
(7 h montando, 1 h eliminando); un cambio de papeles sin noticias en 1 h queda `broken`.

## 9. Panel

- En **Clusters**, dos pestañas: *Service clusters* (Docker Swarm) y *Database clusters*. En el panel cada grupo
  se llama "database cluster"; en la API y la base de datos sigue siendo un grupo de replicación.
- El listado muestra cada clúster con su estado, modo, retraso y una topología pequeña (principal → gateway
  si hace falta → réplica).
- Crear (`/clusters/databases/new`): nodo y contenedor Postgres de cualquier nodo (con la lista de contenedores
  en vivo del nodo), nodo réplica, modo, publicar lecturas y límite de WAL. Los requisitos que no se cumplan
  aparecen como error del paso de comprobación.
- Detalle (`/clusters/databases/{id}`): topología, pasos de montaje, salud (retraso, WAL retenido frente al
  límite, última comprobación), ajustes, avisos, el error del job que falló y las acciones (cambiar papeles,
  promover, pasar a asíncrono, eliminar u olvidar si está promovido). Al cambiar papeles se ven sus pasos, y una
  nota avisa cuando los papeles están intercambiados.
- En la página del nodo, Containers marca el principal, el gateway (relay) y la réplica con un enlace a su
  clúster, y avisa al pararlos o borrarlos. "Replicate database" abre la página de creación con el nodo y el
  contenedor elegidos.

## 10. Plan de trabajo de la etapa 1

1. **agent**: `db.inspect`, `db.replication.prepare`, `db.replica.create`, `db.replication.status`,
   `db.replica.promote`, `db.replication.cleanup`, con tests y una prueba real en el lab con dos instancias
   Incus.
2. **api**: migración de las tablas, runner, handler y spec, permisos y tests de aislamiento, scheduler de
   estado.
3. **lite**: acción en Containers, diálogo con requisitos, progreso y la sección de grupos.

## 11. Hacia las etapas siguientes

- **Etapa 2 (failover)**: la API ya es el tercero que vigila; reutiliza el estado de 5.5 más un chequeo TCP como
  los service monitors. Promueve solo tras N fallos seguidos **y** con la réplica confirmando que perdió el
  stream del principal, y aplica fencing: el agente del antiguo principal lo para en cuanto se reconecta.
  Límite conocido: si la base de datos principal está en el mismo nodo que la API, no hay nadie que haga el
  failover.
- **Etapa 3 (vuelta)**: el antiguo principal se reconstruye como réplica (`pg_rewind` o `pg_basebackup`) y,
  cuando va al día, se vuelve con el cambio de papeles de 5.8.
  El failback automático, solo tras un tiempo estable para no oscilar.
- **Proxy (dirección estable)**: diseñado en `proxy-bases-de-datos.md`. Se adelanta a la etapa 2 porque el
  failover lo necesita.
- **Etapa 4 (clientes)**: la cadena multi-host de libpq (`host=a,b target_session_attrs=read-write`) es lo más
  sencillo; después un nombre en la VPN que AutoHost actualiza, o un proxy.

## 12. Preguntas abiertas

1. ¿Límite de WAL por defecto (2 GB) y umbral de retraso (60 s) razonables para tus nodos?
2. ¿Avisos por Telegram ya en la etapa 1?
3. ¿Se permite elegir varias réplicas desde el principio, o una sola en la etapa 1?
