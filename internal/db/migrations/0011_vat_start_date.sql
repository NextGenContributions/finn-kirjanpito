-- VAT liability / bookkeeping start date ("AlvAlkaa" in Kitsas). VAT periods ending
-- before this date are not offered as returns or deadlines. Empty = legacy two-year window.
ALTER TABLE company
    ADD COLUMN vat_start_date TEXT NOT NULL DEFAULT '';
