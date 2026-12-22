-- Moves due members of the delayed set onto their streams, atomically.
--
-- KEYS[1] = q:delayed   ARGV[1] = now (Unix ms)   ARGV[2] = batch size
-- Returns the number of members removed (moved or malformed).
--
-- Redis runs a script to completion before any other command, so two movers
-- can't both move one member: whichever runs first removes it. The cost is
-- that a long script blocks every client, hence the batch cap.
--
-- Single node only: XADD targets streams not declared in KEYS (see queue.go).
local items = redis.call('ZRANGE', KEYS[1], '-inf', ARGV[1], 'BYSCORE', 'LIMIT', 0, tonumber(ARGV[2]))
for _, m in ipairs(items) do
  -- "stream|id"; '|' is not a magic character in Lua patterns.
  local stream, id = string.match(m, '^(.-)|(.+)$')
  if stream and stream ~= '' then
    redis.call('XADD', stream, '*', 'd', id)
  end
  -- A malformed member is dropped rather than retried for ever: Postgres
  -- still holds the delivery, and the sweeper re-adds it if it is due.
  redis.call('ZREM', KEYS[1], m)
end
return #items
