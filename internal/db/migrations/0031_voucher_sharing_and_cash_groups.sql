DROP TRIGGER voucher_duplicate;
ALTER TABLE vouchers ADD COLUMN shared_document_reason TEXT NOT NULL DEFAULT '';
CREATE TRIGGER voucher_sharing_reason_locked BEFORE UPDATE OF shared_document_reason ON vouchers
WHEN OLD.shared_document_reason <> NEW.shared_document_reason
BEGIN
    SELECT RAISE(ABORT, 'voucher sharing reason is immutable');
END;

-- Repair the broad 19xx fallback from 0022. The 190x/191x ranges and
-- explicitly flagged bank accounts retain their cash classification.
UPDATE accounts
SET pma_group = 'receivables'
WHERE type = 'asset' AND is_bank = 0 AND pma_group = 'cash'
  AND code LIKE '19%' AND code NOT LIKE '190%' AND code NOT LIKE '191%';
