-- Seed standard Finnish small-company chart of accounts (tilikartta)

INSERT OR IGNORE INTO accounts (code, name_fi, name_en, type, pma_group, is_vat_account, is_bank, is_system) VALUES
    ('1230', 'ATK-ohjelmat', 'Software and intangible assets', 'asset', 'assets_intangible', 0, 0, 0),
    ('1250', 'Koneet ja kalusto', 'Machinery and equipment', 'asset', 'assets_tangible', 0, 0, 0),
    ('1700', 'Myyntisaamiset', 'Trade receivables', 'asset', 'receivables', 0, 0, 1),
    ('1910', 'Pankkitili', 'Bank account', 'asset', 'cash', 0, 1, 1),
    ('1918', 'Alv-saaminen', 'VAT receivable', 'asset', 'receivables', 1, 0, 1),

    ('2010', 'Osakepääoma', 'Share capital', 'equity', 'share_capital', 0, 0, 1),
    ('2080', 'Edellisten tilikausien voitto/tappio', 'Retained earnings', 'equity', 'retained_earnings', 0, 0, 1),
    ('2090', 'Tilikauden voitto/tappio', 'Profit (loss) for the period', 'equity', 'current_profit', 0, 0, 1),

    ('2800', 'Ostovelat', 'Trade payables', 'liability', 'liabilities_short', 0, 0, 1),
    ('2939', 'Muut velat', 'Other short-term liabilities', 'liability', 'liabilities_short', 0, 0, 0),
    ('2940', 'Verovelka', 'Income tax payable', 'liability', 'liabilities_short', 0, 0, 0),
    ('2941', 'Ennakonpidätysvelka', 'Payroll withholding payable', 'liability', 'liabilities_short', 0, 0, 0),
    ('2942', 'TyEL-velka', 'Pension insurance (TyEL) payable', 'liability', 'liabilities_short', 0, 0, 0),
    ('2943', 'Sosiaaliturvamaksu', 'Employer social security payable', 'liability', 'liabilities_short', 0, 0, 0),
    ('2960', 'Alv-velka', 'VAT payable', 'liability', 'liabilities_short', 1, 0, 1),

    ('4000', 'Myyntitulot', 'Sales revenue', 'income', 'turnover', 0, 0, 1),
    ('4010', 'EU-palvelumyynti (0 % käännetty verovelvollisuus)', 'EU service sales (0% reverse charge)', 'income', 'turnover', 0, 0, 1),
    ('4020', 'Veroton myynti', 'VAT-exempt sales', 'income', 'turnover', 0, 0, 0),
    ('4900', 'Liiketoiminnan muut tuotot', 'Other operating income', 'income', 'other_income', 0, 0, 0),

    ('5000', 'Materiaalit ja palvelut', 'Materials and services', 'expense', 'materials', 0, 0, 0),
    ('6000', 'Liiketoiminnan muut kulut', 'Other operating expenses', 'expense', 'other_expenses', 0, 0, 0),
    ('6100', 'Ohjelmistot ja pilvipalvelut', 'Software and cloud services', 'expense', 'other_expenses', 0, 0, 0),
    ('6200', 'Ulkopuoliset palvelut', 'External services', 'expense', 'other_expenses', 0, 0, 0),
    ('6300', 'Pankkikulut', 'Bank fees', 'expense', 'other_expenses', 0, 0, 0),
    ('6400', 'Toimitilakulut', 'Premises and rent', 'expense', 'other_expenses', 0, 0, 0),
    ('6500', 'Matkakulut', 'Travel expenses', 'expense', 'other_expenses', 0, 0, 0),
    ('6600', 'Markkinointi', 'Marketing', 'expense', 'other_expenses', 0, 0, 0),
    ('7000', 'Palkat ja palkkiot', 'Salaries and fees', 'expense', 'staff_costs', 0, 0, 0),
    ('8000', 'Suunnitelman mukaiset poistot', 'Planned depreciation', 'expense', 'depreciation', 0, 0, 1),
    ('9000', 'Rahoitustuotot', 'Financial income', 'income', 'financial_income', 0, 0, 0),
    ('9100', 'Rahoituskulut', 'Financial expenses', 'expense', 'financial_expenses', 0, 0, 0),
    ('9900', 'Tuloverot', 'Income taxes', 'expense', 'income_taxes', 0, 0, 0);
