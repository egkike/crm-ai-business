# bookings — F3: reservas sobre staff agendable

Abre la Fase 3 (RF10). Tres decisiones de producto del owner fijadas antes del código:
duración configurable por clase de cita con override por ítem, sin overbooking, y
excepciones en ambas direcciones. PRD 1.14.

## Specs

- **S1** — *RF10 verbatim (PRD 1.14)*:

**RF10: Reservas sobre staff agendable (tres clases de cita)**
- **Descripción**: staff con `is_bookable` tiene horarios semanales, excepciones y
  `buffer_min` opcional (traslado/preparación entre reservas). Slots disponibles se calculan
  contra duración, horarios, excepciones, buffer y reservas activas. **Clases de cita**
  (`bookings.kind`): **servicio** presencial, **domicilio** (asistencia técnica, con
  `address` obligatoria) y **delivery** (ventana del negocio, ítem vendido como contexto, con
  `address`). **Duración del agendamiento**: el negocio configura la duración de cada clase
  (`service_min`, `onsite_min`, `delivery_min`); cuando el ítem del catálogo lleva
  `duration_min`, ese valor **sobrescribe** la duración de su clase (el ítem manda si está
  cargado; sin él, manda la clase). Búsqueda de disponibilidad por **staff específico o por
  área** (cualquier staff agendable del área; el sistema elige por earliest-slot o round-robin
  configurado). Dirección: `bookings.address` con pre-carga opcional desde
  `clients.default_address` (+ coordenadas si el Cliente compartió su ubicación por WhatsApp;
  la live location nunca se almacena). **Excepciones en ambas direcciones**:
  `hours_exceptions` declara **bloqueos** (cierran un rango que el horario semanal abría —
  vacaciones, feriados) y **ventanas extra** (abren un rango que el semanal no cubría — un
  sábado especial); el disponible de un día es `horario semanal ∪ ventanas extra − bloqueos`,
  y ante solapamiento **el bloqueo gana**. **Sin overbooking**: dos reservas **activas** no
  pueden solaparse para el mismo staff agendable; el intento se rechaza con error semántico y
  no escribe nada. Crear/cancelar/reprogramar desde chat (cliente) o panel; agenda legible por
  el propio staff.
- **Prioridad**: Must (F3)
- **Criterios de Aceptación**:
  - [ ] Dado un staff agendable con horario 9–13, `service_min=30` y una reserva existente
    10–10:30, cuando se buscan slots de 30 min ese día, entonces 10:00 no aparece y 10:30 sí.
  - [ ] Dado un staff con `buffer_min=30` y una reserva hasta las 10:00, cuando se buscan
    slots ese día, entonces no se ofrece ninguno antes de las 10:30.
  - [ ] Dado un ítem del catálogo con `duration_min=45` y `service_min=30`, cuando se agenda
    una cita de clase servicio con ese ítem, entonces la reserva dura 45 y el slot se calcula
    con 45; con un ítem sin `duration_min`, la misma cita dura 30.
  - [ ] Dado un staff cuyo horario semanal no incluye el sábado y una ventana extra el sábado
    10–14, cuando se buscan slots ese sábado, entonces aparecen los de 10–14 y ninguno fuera
    de ese rango; una ventana extra solapada con un bloqueo no ofrece slots.
  - [ ] Dado un staff con una reserva activa 10–10:30, cuando otro cliente pide ese horario,
    entonces se rechaza con error semántico y no se crea ninguna reserva.
  - [ ] Dado un cliente que pide "que venga un técnico a mi casa", cuando Hermes busca
    disponibilidad por área, entonces obtiene el próximo slot de cualquier staff agendable
    del área y la reserva se crea con `kind=domicilio` y la dirección del cliente.
  - [ ] Dado un delivery de un producto vendido sin tienda online, cuando Hermes agenda
    con el repartidor (staff agendable), entonces la reserva se crea con `kind=delivery`,
    la ventana de `delivery_min` y el ítem como contexto — nunca con la duración del
    producto.
  - [ ] Dado un Cliente que comparte su ubicación por WhatsApp y pide un técnico, cuando
    Hermes agenda la visita, entonces la reserva congela dirección y coordenadas y
    confirma la dirección en texto.
  - [ ] Dado un cliente con reserva activa, cuando pide cancelarla por WhatsApp, entonces
    queda `cancelada` y el slot vuelve a estar disponible.

- **S2** — *Modelo de datos (§3, verbatim)*: las filas que esta feature activa.

| `bookings` | Reservas | client + staff agendable + datetime + estado (activa/cancelada/reprogramada); `kind` (servicio\|domicilio\|delivery) + `address` (obligatoria en domicilio/delivery) + `lat`/`lng` opcionales (congeladas de la ubicación del Cliente); duración: configurada por clase de cita (`service_min`/`onsite_min`/`delivery_min` en `business_profile`); `catalog_items.duration_min` del ítem **sobrescribe** la de su clase cuando está cargado (el ítem es contexto, no la única fuente) |



| `catalog_items` | Catálogo unificado | `kind` (producto\|servicio), nombre, `description` (qué es, corto), `use_cases` **nullable** (qué problemas resuelve, para quién — alimenta el `[RESULTADO]` de RF23 y el FTS), `limitations` **nullable** (qué NO cubre — honestidad pre-venta), precio, `sales_url` nullable (deep-link de compra online), `duration_min` opcional solo para servicios — cuando está cargado **sobrescribe** la duración de su clase de cita al agendar (RF10); no es requisito para ser reservable |

| `business_profile` | Perfil del negocio | nombre, descripción, canales (`messenger_platform`, `messenger_id`), **`phone` (llamadas, distinto del `messenger_id`) + `email` + `website_url` + `social_links` (mapa red→URL, ej. Instagram/Facebook) — datos de contacto y web que Hermes comparte al Cliente que los pide**, **`address` + `lat`/`lng` opcionales + `maps_url`** (ubicación compartible: Hermes la pasa al Cliente que la pide, conduciendo hacia el turno), `online_store_url` opcional (fallback de venta online), `service_min`/`onsite_min`/`delivery_min` (duración por clase de cita — el default del agendamiento, RF10; `default_delivery_min` queda como alias de compatibilidad de `delivery_min`), config de fidelización (umbral de inactividad, umbral de seguimiento de leads) |

## Tasks

| ID | Specs | Work unit | Commit |
|---|---|---|---|
| T1 | S1, S2 | migración v6 + dominio: `bookings`, `schedules`, `hours_exceptions` (bloqueo/extra), minutos por clase en `business_profile`; entidades con `Validate`, ports de repositorio | — |
| T2 | S1 | cálculo de slots (dominio puro): `semanal ∪ extra − bloqueos`, `buffer_min`, duración efectiva (clase, con override del ítem); tabla de casos de borde | — |
| T3 | S1 | use cases: crear/cancelar/reprogramar con la invariante de no-solapamiento (rechazo semántico, sin escritura), resolución por staff o por área (earliest-slot / round-robin), doble RBAC | — |
| T4 | S1 | tools MCP de reservas: `get_availability`, `create_booking`, `cancel_booking`, `reschedule_booking`, `list_agenda` + wiring y mapa RBAC | — |
| T5 | S1 | tools de administración del staff agendable: horario semanal, ventanas extra y bloqueos (Owner/Admin, validación íntegra) | — |
| T6 | S1 | docs (`docs/demo.md` §F3) + DoD verificado end-to-end + cierre de la fase | — |

## Log

- **L1** — Pedido del owner (verbatim): «1. configurable por clase de cita. 2. sin overbooking.
  3. ambas» y, ante la elección entre dos lecturas de (1): «Hagamos la B) Clase es el default,
  duration_min del ítem sobreescribe si está cargado. Más flexible, dos lugares.»
- **L2** — Registro de la decisión (PRD 1.14): (a) `service_min`/`onsite_min`/`delivery_min`
  son el default del agendamiento y `catalog_items.duration_min` **sobreescribe** cuando está
  cargado; (b) dos reservas activas no pueden solaparse para el mismo staff — el PRD era mudo
  y ahora lo dice, con rechazo semántico y sin escritura parcial; (c) `hours_exceptions`
  declara bloqueos **y** ventanas extra, con `semanal ∪ extra − bloqueos` y el bloqueo ganando.
- **L3** — Riesgo declarado de F3: `Risk: item 1 (migración v6: crea tablas, toca
  `business_profile` y agrega FKs desde `bookings`) + item 3 (los tools MCP de reservas son
  contrato que Hermes consume)`. Verificación: migración testeada sobre DB v5 real, tests por
  capa, verifier independiente y review nativo por work unit.
