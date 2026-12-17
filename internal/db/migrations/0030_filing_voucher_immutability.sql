CREATE TRIGGER filing_voucher_no_update BEFORE UPDATE ON vouchers
WHEN EXISTS (SELECT 1 FROM eu_sales_list_evidence WHERE voucher_id = OLD.id)
  OR EXISTS (SELECT 1 FROM statutory_filing_events WHERE voucher_id = OLD.id)
BEGIN
    SELECT RAISE(ABORT, 'filing vouchers are immutable');
END;

CREATE TRIGGER filing_voucher_no_delete BEFORE DELETE ON vouchers
WHEN EXISTS (SELECT 1 FROM eu_sales_list_evidence WHERE voucher_id = OLD.id)
  OR EXISTS (SELECT 1 FROM statutory_filing_events WHERE voucher_id = OLD.id)
BEGIN
    SELECT RAISE(ABORT, 'filing vouchers are immutable');
END;

CREATE TRIGGER filing_voucher_no_replace BEFORE INSERT ON vouchers
WHEN EXISTS (SELECT 1 FROM eu_sales_list_evidence WHERE voucher_id = NEW.id)
  OR EXISTS (SELECT 1 FROM statutory_filing_events WHERE voucher_id = NEW.id)
BEGIN
    SELECT RAISE(ABORT, 'filing vouchers are immutable');
END;
