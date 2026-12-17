-- New installs number invoices per client: {CLIENT}-{YYYY}-{SEQ}.
-- Only a database nobody has set up yet (no account, no invoices) still on
-- the old default changes; an install in use keeps its format.
UPDATE settings SET number_format = '{CLIENT}-{YYYY}-{SEQ}'
WHERE number_format = 'INV-{YYYY}-{SEQ:3}'
  AND NOT EXISTS (SELECT 1 FROM users)
  AND NOT EXISTS (SELECT 1 FROM invoices);
