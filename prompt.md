Build a Proof of Concept (PoC) for a "Reserved Unit Service" using Golang (Gin framework) and Redis.

Context: 
A financial system where users reserve fund units. Reservations must be atomic to prevent overselling. 
We use a "Deduct on Reserve" strategy with a 60-second TTL.

Technical Requirements:
1. Precision: Use Decimal(18,4). In Redis, store values as integers scaled by 10,000 to avoid floating-point issues.
2. Redis Keys: 
   - Inventory: "fund:inv:{fundCode}" (String)
   - Reservation: "fund:resv:{reservedId}" (Hash)
   - Idempotency: "fund:lock:{transactionNo}" (String)
3. API Endpoints:
   - POST /api/v1/fund/:fund_code/reserve: 
     - Use a Lua script to check balance and DECRBY inventory atomically.
     - Generate a UUID for reservedId.
     - Set a 60s TTL on the reservation and lock.
     - Return JSON matching this format: {"code": 200, "message": "success", "data": {"transactionNo": "...", "transactionType": "...", "unit": 10.0, "reservedId": "...", "expireAt": "..."}}
   - POST /api/v1/fund/confirm: 
     - Request: {reservedId, transactionNo}
     - Logic: Delete the reservation and lock keys. (Units stay deducted).
   - POST /api/v1/fund/cancel: 
     - Request: {reservedId}
     - Logic: Fetch units from Hash, INCRBY them back to inventory, delete reservation keys.
4. Automatic Rollback: 
   - Implement a Redis Keyspace Notification listener. 
   - If a reservation key expires, automatically INCRBY the units back to the inventory.

Deliverables:
- main.go (Router and server setup)
- redis/ (Client setup and Lua script)
- handlers/ (Reserve, Confirm, Cancel logic)
- A README with redis-cli commands to seed the inventory for testing.
- docker compose all redis and this poc application
- makefile for quickly demo
- lite web for demo
