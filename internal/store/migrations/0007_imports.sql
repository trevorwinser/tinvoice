-- Imported invoices (issue #21, M14).
--
-- An invoice brought in from another system keeps its original number,
-- dates and payments. imported_from names the system ('harvest', or
-- whatever the importer sent); it's '' for invoices made in tinvoice.
ALTER TABLE invoices ADD COLUMN imported_from TEXT NOT NULL DEFAULT '';
