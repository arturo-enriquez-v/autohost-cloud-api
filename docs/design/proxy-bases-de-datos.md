# Proxy de bases de datos

Estado: propuesta · 2026-12-18 · Repos: agent, api, lite · Sigue a `replicas-bases-de-datos.md` (etapa 4, y
base de la etapa 2)

## 1. Qué es

Hoy una app se conecta directamente al contenedor principal de un database cluster. Tras un cambio de papeles
(o una promoción) el principal está en otro nodo y hay que cambiar la app a mano.

El proxy es un **punto de acceso fijo** delante del cluster: la app se conecta al proxy y el proxy la manda
al principal que esté activo en cada momento. Cuando AutoHost cambia el principal, reapunta los proxies; la
app solo nota una reconexión.

```
app ──► proxy (labdb-proxy:5432) ──► principal actual (nodo A o nodo B)
                                        │ replicación
                                        ▼
                                     réplica
```

Es también la pieza que hace útil el failover automático (etapa 2): sin ella, AutoHost promovería la réplica
pero las apps seguirían apuntando al principal caído.

## 2. Principio: el proxy no decide

Quién es el principal lo decide **solo la API** (que ya lleva el estado del cluster) y lo comunica a los
proxies. Un proxy no mira las bases para elegir por su cuenta: dos proxies que vieran cosas distintas durante
un corte de red mandarían escrituras a bases distintas (split-brain). Un proxy que no recibe la orden sigue
apuntando a donde estaba; los casos en que eso apunta a una base que ya no es principal están en 7.

## 3. Dónde vive el proxy

| Opción | A favor | En contra |
|---|---|---|
| En la API | Un solo sitio que ya sabe quién es el principal | Todo el tráfico de todas las bases pasa por el plano de control: si la API cae o se reinicia, caen todas las conexiones. La API corre en Cloud Run o en un VPS, a menudo fuera de la VPN, lejos de los nodos. Mezcla plano de control y de datos. **Descartada** |
| En un nodo dedicado | Una sola dirección para todo | Un salto más y un punto único de fallo nuevo, salvo que se monten dos con una IP virtual, que por la VPN no se puede |
| **En los nodos que lo necesitan** | Ningún fallo nuevo: el proxy junto a la app cae con la app. Latencia mínima. Las apps lo encuentran por nombre en su red Docker | Hay que reapuntar varios proxies en cada cambio. Se resuelve con un job idempotente por proxy (4.3) |

**Propuesta:** el proxy es un recurso de **nodo**, como el relay. El usuario crea **puntos de acceso** del
cluster en los nodos que quiera:

- **En los nodos de sus apps**: el proxy se une a la red Docker de la app y la app se conecta por nombre
  (`labdb-proxy:5432`). Es el caso principal.
- **En los nodos del cluster**, publicado en la IP de VPN del nodo: para clientes de fuera (un portátil en la
  VPN, otra herramienta). Con un proxy en cada nodo del cluster, el cliente puede usar los dos
  (`host=a,b`) y le da igual cuál responda: los dos van al mismo principal.

La API no lleva tráfico: guarda los puntos de acceso, decide el destino y se lo manda a cada agente.

El heartbeat sigue la misma lógica (sección 8): **no es un servicio que se despliegue** en un nodo. Cada
agente informa por el stream gRPC que ya tiene abierto, y la API hace de árbitro.

## 4. Diseño

### 4.1 El contenedor

- Nombre `autohost-dbproxy-<grupo>`, etiquetas `autohost.dbreplica.group=<grupo>` y
  `autohost.dbreplica.role=proxy`. Hay un proxy por cluster y nodo.
- Imagen **HAProxy** fijada por versión (`haproxy:3.x-alpine`), en modo TCP. Frente a socat (el relay
  actual) aporta límites de conexiones, timeouts, un estado "en pausa" y recarga sin cortar el proceso.
- La configuración la genera el agente en su directorio de datos
  (`/var/lib/autohost/dbproxy/<grupo>/haproxy.cfg`) y se monta en solo lectura. **El archivo es el estado**:
  tras un reinicio del nodo el proxy vuelve con su último destino.
- Un `listen` con un solo `server`, el principal actual. Si está en pausa, `server ... disabled`: rechaza
  conexiones nuevas con un error claro en vez de colgarlas.
- Cambiar de destino es reescribir el archivo y recargar (`docker kill -s HUP`). Con `hard-stop-after` corto
  (5 s), el proceso viejo corta las conexiones que quedaban con el principal anterior, así que nadie sigue
  escribiendo en él.
- `timeout client/server` largos (1 h) con keepalive TCP, porque las conexiones a Postgres son largas. Además
  `maxconn`.

### 4.2 Hacia dónde apunta

A la dirección por la que el principal es alcanzable en la VPN, la misma que usa la réplica: `primary_host` y
`primary_port`. Eso es el puerto publicado o el relay (gateway). Funciona desde cualquier nodo, incluido el
del propio principal.

Consecuencias:

- El relay deja de ser "solo para la réplica": pasa a ser **cómo se llega al principal por la VPN**. Hoy ya
  reenvía cualquier conexión. Lo que limita es `pg_hba.conf`, donde la regla del grupo solo deja replicar al
  rol `autohost_replicator`.
- Las conexiones de las apps llegan a Postgres desde la IP del relay o del nodo del proxy, no desde la de la
  app. Con el `pg_hba.conf` de la imagen oficial (`host all all all scram-sha-256`) entran con su usuario y
  contraseña de siempre. Con reglas por IP, el usuario tiene que permitir esas direcciones: el panel lo avisa.
- El proxy no toca la autenticación ni el TLS: pasa bytes. No guarda credenciales.

Tras una **promoción manual**, la réplica promovida no es alcanzable por la VPN si no estaba publicada. Hace
falta exponerla, que es lo mismo que necesita el failover (etapa 2): un job `db.expose` que reutiliza
`reachablePort`/`startRelay` de `db.replication.prepare` sin crear rol, slot ni regla de replicación. Hasta que
exista, los proxies de un cluster promovido quedan en pausa con un aviso.

### 4.3 Jobs del agente

- **`db.proxy.apply`**, idempotente. Recibe el estado deseado completo y deja el contenedor igual, sea crearlo
  o cambiarlo:
  ```json
  {"group_id": "…", "alias": "labdb-proxy", "networks": ["app-net"],
   "publish_ip": "100.64.0.1", "publish_port": "5432",
   "target_host": "100.64.0.9", "target_port": "32769", "paused": false}
  ```
  - Crea el contenedor si falta.
  - Lo une o lo saca de las redes con el alias (`docker network connect --alias`).
  - Publica en `publish_ip:publish_port` (solo IP de VPN, nunca `0.0.0.0`; comprueba que el puerto está libre).
  - Reescribe la configuración y recarga solo si el destino o la pausa cambian.

  Devuelve el destino aplicado. Las validaciones son las de siempre: IPs, puertos, nombres de red y alias.
- **`db.proxy.remove`**: borra el contenedor y su directorio. Solo toca lo etiquetado con el grupo.
- **`db.replication.status`** del rol primario o réplica no cambia. Un nuevo rol `proxy` devuelve si corre y
  a qué apunta, para que la API corrija los que se quedaron atrás (4.5).

### 4.4 API

Tabla `db_replication_endpoints`:
- `id`, `group_id`, `node_id`;
- `alias`, `networks text[]`, `publish_port`;
- `applied_host`, `applied_port`, `paused`;
- `status` (`applying`, `ready`, `failed`), `error`, `failed_job_id`, fechas.

Un único índice: un punto de acceso por grupo y nodo.

| Ruta | Permiso |
|---|---|
| `POST /v1/db-replication/groups/{id}/endpoints` `{node_id, networks, publish_port}` | `containers:deploy` en ese nodo y ser dueño del grupo |
| `PATCH …/endpoints/{endpointId}` (redes y puerto) | igual |
| `DELETE …/endpoints/{endpointId}` | igual |

Los puntos de acceso van dentro del grupo (`endpoints` en `GET` del grupo y de la lista): no hay una ruta
para listarlos. Las redes del nodo se piden con el job `docker.networks.list` por `/v1/jobs` (con
`containers:read`, como `container.list`). Los jobs de un punto de acceso guardan su `endpoint_id` en
`db_replication_jobs`. Solo cuenta el resultado del último `apply` enviado (`last_job_id`): uno anterior que
llega tarde no cambia nada.

Notas sobre permisos y redes:
- El proxy no da acceso a los datos (hacen falta las credenciales de Postgres). Por eso no pide
  `terminal:exec`, a diferencia de crear el cluster, que copia la base entera.
- Las redes se eligen de una lista que el nodo ya informa (`docker network ls`). Se rechazan `host`, `none` y
  las del propio cluster (`autohost-dbnet-*`).

**Destino deseado de un grupo** (`desiredTarget(g)`):

| Estado del grupo | Destino |
|---|---|
| `streaming`, `lagging`, `broken`, `switching` hasta el intercambio de papeles | `primary_host:primary_port` |
| `switching` desde el intercambio | la dirección nueva |
| `promoted` | en pausa hasta que exista `db.expose` |
| `provisioning`, `failed`, `removing` | en pausa |

Cada vez que el destino cambia, la API manda `db.proxy.apply` a **todos** los puntos de acceso del grupo, sin
esperar unos por otros. Un nodo desconectado lo recibe al reconectar: los jobs pendientes ya se reenvían.

### 4.5 Integración con lo que ya hay

- **Cambio de papeles**:
  - En el paso `preparing`, justo al intercambiar los papeles en el grupo, se manda `db.proxy.apply` con la
    dirección nueva a todos los proxies, antes de `db.switchover.follow`.
  - No hace falta pausarlos antes: entre la parada del principal y el intercambio, el proxy apunta a un
    principal parado y la app recibe "connection refused". Es la misma pausa de escrituras que ya existe.
  - Si el cambio se deshace (`abortSwitch`), los proxies no se han tocado.
- **Corrección periódica**: el sondeo de estado (y luego el heartbeat) pregunta a cada proxy su destino. Si
  no coincide con `desiredTarget`, la API reenvía `apply`. Así un proxy que se perdió la orden acaba en su
  sitio.
- **Eliminar el cluster**:
  - Antes se borran sus proxies (`db.proxy.remove`). La eliminación espera esos resultados como espera los
    del principal y la réplica.
  - Con proxies en nodos desconectados, el job queda pendiente; tras un tiempo se da por hecho, como
    `FailStale`.
- **Nodo del cluster que se elimina**: `ON DELETE CASCADE` de `node_id`, como ya hace el grupo.

### 4.6 Panel

- En el detalle del cluster, una tarjeta **Connect**:
  - la lista de puntos de acceso con su nodo, su estado y a dónde apuntan;
  - la cadena de conexión lista para copiar: `postgres://USER:PASSWORD@labdb-proxy:5432/DB` desde las redes
    unidas, `postgres://…@100.64.0.1:5432/DB` desde la VPN, y la variante multi-host si hay más de uno
    publicado.
- **Add access point**: nodo, redes de ese nodo (desde la lista de redes que informa el nodo) y, opcional,
  puerto en la VPN.
- La topología muestra los proxies apuntando al principal actual. Tras un cambio de papeles se ve que siguen
  al principal.
- En Containers del nodo, el proxy se marca como los demás contenedores del cluster ("Access point of X").

## 5. Seguridad

- El proxy publicado escucha **solo en la IP de VPN** del nodo, como el relay: no se expone a Internet.
- No guarda secretos ni ve contraseñas (pasa TCP). El TLS de Postgres, si se usa, llega de punta a punta.
- El alias y las redes vienen del usuario: se validan con los mismos patrones que los nombres de contenedor,
  y solo redes que existen en el nodo.
- Unir el proxy a una red de otra app la hace alcanzable desde esa red. Pide `containers:deploy` en el nodo,
  como desplegar cualquier contenedor.
- El destino lo pone siempre la API desde el estado del grupo, nunca el cuerpo de una petición del usuario.

## 6. Límites conocidos

- Las conexiones abiertas se cortan en cada cambio de principal: la app tiene que saber reconectar. Lo
  hacen casi todas las que usan un pool.
- Postgres ve la IP del relay o del proxy, no la del cliente. `pg_stat_activity` deja de distinguir apps
  por IP: se identifican por `application_name`.
- El proxy no reparte lecturas a la réplica. Un punto de acceso de solo lectura (que apunte a la réplica)
  queda para después, si se pide.
- Un salto de red más cuando la app está en el mismo nodo que el principal. Si el proxy está en el nodo del
  principal, puede ir por la red Docker (`target` = contenedor), pero obliga a cambiar el destino según el
  nodo. Se deja para una mejora.

## 7. Qué pasa en cada fallo

| Situación | Efecto |
|---|---|
| El nodo del proxy está desconectado durante un cambio | Sigue apuntando al principal antiguo, que tras el cambio es la réplica (solo lectura): las escrituras fallan, sin corromper nada. Al reconectar recibe el destino nuevo |
| El proxy se borra a mano | La corrección periódica lo crea de nuevo (como el relay) |
| La API cae | Los proxies siguen apuntando al principal de siempre: las apps no notan nada |
| Failover (etapa 2) con el principal antiguo vivo y aislado | El proxy se reapunta a la réplica promovida. Los proxies que no recibieron la orden siguen yendo al antiguo, que se protege solo (fencing: sección 8) |

## 8. Esbozo: heartbeat y failover (etapa 2)

Se diseñará en detalle después del proxy. La idea, para que el proxy encaje con ella:

- **Heartbeat**: cada agente con un cluster activo manda su estado por el stream gRPC cada 5–10 s. Ese estado
  incluye: si la base corre y si acepta escrituras o está en recuperación; el estado de la replicación y su
  retraso; y el destino de sus proxies. No crea jobs, así que sustituye al sondeo con jobs cada dos minutos.
  Es un cambio del proto. **No es un contenedor ni un servicio en un nodo**: va dentro del agente.
- **Árbitro**: la API. Es el tercero que ven los dos nodos. Un testigo en un tercer nodo solo haría falta para
  hacer failover con la API caída, y entonces tampoco se podrían reapuntar los proxies.
- **Regla de dos de tres**: la API solo promueve si ha perdido al principal (su agente desconectado o su base
  caída durante N latidos) **y** la réplica confirma que perdió el stream. Si solo falla el enlace entre las
  bases, no se promueve.
- **Fencing**: el agente del principal que pierde a la vez la API y la réplica durante X segundos pone su
  base en solo lectura (o la para). La API espera más que X antes de promover.
- **Después**:
  - el primario antiguo no se reengancha solo, porque en modo asíncrono puede tener escrituras que la réplica
    no recibió;
  - el grupo queda "failed over" con **Rebuild as replica** (copia nueva desde el nuevo principal);
  - los proxies apuntan al nuevo principal con `db.expose`.

## 9. Plan de trabajo

1. **agent**:
   - `db.proxy.apply`, `db.proxy.remove` y el rol `proxy` en `db.replication.status`, con tests;
   - lista de redes del nodo si no se informa ya;
   - prueba con Docker en local: reapuntar con conexiones abiertas y comprobar que se cortan y reconectan.
2. **api**:
   - migración `db_replication_endpoints`, rutas, spec y tests de permisos y aislamiento;
   - `desiredTarget` y su envío en el cambio de papeles;
   - corrección en el sondeo y proxies en la eliminación.
3. **lite**: tarjeta Connect, alta y baja de puntos de acceso, cadenas de conexión, topología y marcas en
   Containers.
4. **lab**:
   - una app en un nodo conectada al proxy, cambio de papeles de ida y vuelta, con la app escribiendo todo el
     tiempo;
   - proxy en un nodo desconectado durante el cambio.

## 10. Preguntas abiertas

1. ¿HAProxy, o seguir con socat (más simple, pero sin pausa ni límites, y un cambio de destino recrea el
   contenedor)?
2. ¿Al crear un cluster se crean puntos de acceso en los dos nodos del cluster por defecto, o solo cuando el
   usuario los añade?
3. ¿El nombre por defecto del alias: `<contenedor>-proxy`, o el nombre del cluster?
4. ¿Hace falta ya el punto de acceso de solo lectura, o más adelante?
