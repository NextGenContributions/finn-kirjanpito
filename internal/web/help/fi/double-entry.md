# Kahdenkertainen kirjanpito selkokielellä

Suomessa jokaisen osakeyhtiön (**Oy**) on pidettävä **kahdenkertaista kirjanpitoa**. Vaikka termi kuulostaa tekniseltä, perusajatus on yksinkertainen: jokaisessa liiketapahtumassa kirjataan sekä **mistä raha tai arvo tuli** että **mihin se meni**. Koska molemmat puolet kirjataan täsmälleen samalla euromäärällä, kirjanpito pysyy aina tasapainossa.

## Debet ja kredit ilman arvuuttelua

Jokaisella tilillä on **debet**-puoli ja **kredit**-puoli. Sen sijaan että miettisit sanojen arkimerkitystä, katso miten eri tiliryhmät käyttäytyvät:

- **Vastaavaa eli varat** (`1xxx`, kuten `1910` Pankkitili tai `1700` Myyntisaamiset): **debet lisää** saldoa ja **kredit vähentää** sitä.
- **Kulut** (`5xxx–9xxx`, kuten `6100` Ohjelmistot): **debet lisää** kuluja.
- **Velat** (`28xx–29xx`, kuten `2800` Ostovelat tai `2960` Alv-velka): **kredit lisää** velkaa ja **debet vähentää** sitä.
- **Oma pääoma** (`20xx`, kuten `2010` Osakepääoma): **kredit lisää** omaa pääomaa.
- **Tuotot** (`4xxx`, kuten `4000` Myyntitulot): **kredit lisää** liikevaihtoa.

Jokaisessa tositteessa debet-summien ja kredit-summien täytyy olla täsmälleen yhtä suuret.

## Käytännön esimerkit

Kun vahvistat kotimaisen myyntilaskun, jonka veroton hinta on 100,00 € ja ALV 25,5 % (25,50 €):

```text
Debet   1700 Myyntisaamiset   125,50 €
Kredit  4000 Myyntitulot      100,00 €
Kredit  2960 Alv-velka         25,50 €
```

Kun asiakas maksaa 125,50 € yhtiön pankkitilille:

```text
Debet   1910 Pankkitili       125,50 €
Kredit  1700 Myyntisaamiset   125,50 €
```

Myyntisaamiset-tili (`1700`) siis kasvaa laskua lähetettäessä ja nollautuu maksun saapuessa.

## Miksi kirjattuja vientejä ei voi muokata

Kirjanpitolain (**KPL 2:5**) mukaan kirjausketjun on oltava katkeamaton ja todennettava: jo kirjattuja vientejä ei saa poistaa eikä muuttaa jälkikäteen. Jos tapahtumaan on jäänyt virhe, alkuperäinen vienti jätetään talteen ja virhe korjataan **oikaisutositteella** (*vastakirjaus*), joka kääntää debetin ja kreditin päinvastoin, minkä jälkeen kirjataan oikea vienti. Tämä ohjelmisto estää muokkauksen teknisesti ja kirjaa kaikki peruutukset muutoslokiin.

## Lähteet

- [Kirjanpitolaki 1336/1997, 2 luku (Finlex)](https://www.finlex.fi/fi/laki/ajantasa/1997/19971336)
- [Karma Accounts — Finnish GAAP (FAS)](https://karmaaccounts.fi/articles/finnish-gaap-fas)
- [Tilitoimisto N.M — Bookkeeping in Finland 2026](https://tilitoimistonm.fi/en/blogi/bookkeeping-finland-guide)
