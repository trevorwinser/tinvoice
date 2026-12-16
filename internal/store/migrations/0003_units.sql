-- The list of line units offered on invoice lines (Settings → Invoicing),
-- as a JSON array. Seeded with the default unit, then the units already
-- used on lines, most used first.
ALTER TABLE settings ADD COLUMN units TEXT NOT NULL DEFAULT '[]';
UPDATE settings SET units = (
  SELECT json_group_array(u) FROM (
    SELECT u FROM (
      SELECT default_unit AS u, 0 AS o, 0 AS n FROM settings WHERE trim(default_unit) <> ''
      UNION ALL
      SELECT min(unit), 1, count(*) FROM invoice_lines
      WHERE trim(unit) <> '' AND lower(unit) <> (SELECT lower(default_unit) FROM settings)
      GROUP BY lower(unit)
    ) ORDER BY o, n DESC, lower(u) LIMIT 100
  )
);
