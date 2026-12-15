-- Add company default UI language setting
ALTER TABLE company ADD COLUMN default_lang TEXT NOT NULL DEFAULT 'en' CHECK(default_lang IN ('en', 'fi'));
