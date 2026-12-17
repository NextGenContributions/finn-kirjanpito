# Tilinavaus

Kun yritys siirtää kirjanpitonsa tähän sovellukseen toisesta järjestelmästä tai aloittaa kirjanpidon täällä uuden tilikauden alussa, jo olemassa olevat saldot siirretään kerran. Tämä on **tilinavaus**. Avaa **Tilit → Tilinavaus** (tai linkki Tilinpäätös-sivulla).

## Vaihe vaiheelta

1. **Siirtopäivä.** Ensimmäinen päivä, jonka sovellus kattaa, yleensä tilikauden ensimmäinen päivä (esim. `2026-01-01`). Saldot syötetään edellisen päivän lopun mukaisina.
2. **Lähde.** Kerro, mistä luvut ovat peräisin, esim. *"Procountor tase 31.12.2025, allekirjoitettu tilinpäätös"*, ja säilytä asiakirja tositteena.
3. **Tilien saldot.** Kirjoita jokainen tasetili positiivisena tilin normaalin suunnan mukaan: vastaavaa debet, vieras ja oma pääoma kredit. Käytä miinusmerkkiä vain vastakkaiselle saldolle. Tyypillisiä rivejä:
   - pankki `1910`, myyntisaamiset `1700`, käyttöomaisuus `1230`/`1250`;
   - ostovelat `2800`, lainat, **ALV-siirto**: maksamaton arvonlisävero (`2960`) tai aiemman kauden ALV-saatava;
   - osakepääoma `2010`, edellisten tilikausien voitto `2080`, edellisen kauden tulos `2090`.
4. **Avoimet erät.** Luettele jokainen maksamaton myyntilasku (asiakas, laskunumero, päivä, eräpäivä, summa) ja ostolasku (toimittaja, viite, päivä, eräpäivä, summa). Liitä CSV-teksti tai lataa tiedosto; sarakkeet näkyvät kunkin kentän alla. Summien **on oltava samat** kuin tilien `1700` ja `2800`.
5. **Käyttöomaisuus.** Luettele hyödykkeet hankintamenoineen, kertyneine poistoineen ja käyttöaikoineen, jotta poistot jatkuvat. Kirjanpitoarvon on vastattava tilin saldoa.
6. **Esikatselu.** Tallenna luonnos. Esikatselu näyttää summat, täsmäytykset ja avausviennin. Kirjaaminen estetään niin kauan kuin virheitä on, ja jokainen virhe nimeää eron, esim. *"Eriteltyjen myyntisaamisten summa on 1 200,00 €, mutta tilin 1700 Myyntisaamiset saldo on 1 000,00 €"*.
7. **Kirjaa.** Siirtopäivälle kirjataan yksi täsmäävä vienti (lähde *opening*).

## Mitä tilinavaus tekee ja mitä ei

- **Avauslaskujen maksut** kuittaavat vain saamisen tai velan (pankki ↔ `1700`/`2800`). Ne **eivät synnytä uutta myyntiä, ostoa eikä ALV:ta**: myynti tai osto verotettiin aiemmassa järjestelmässä.
- Avauslaskuja **ei lasketa** ALV-ilmoituksiin, ALV-rekisteröinnin liikevaihtorajaan, yhteisömyyntien ilmoitukseen eikä puuttuvien tositteiden tarkistukseen.
- **ALV-siirto** on aiemman kauden saldo. Maksa tai vastaanota se ALV-tilityksenä; se ei koskaan näy uutena verona ilmoituksessa.
- Tase ja saldoluettelo sisältävät tilinavauksen siirtopäivästä alkaen. Tilinavaus antaa myös ensimmäisen tilinpäätöksen **vertailutiedot**: syötä edellisen kauden tuloslaskelma tuotto- ja kulutilien sarakkeeseen *Edellinen tilikausi*. Kun siirtopäivä on tilikauden ensimmäinen päivä, avaussaldot ovat edellisen tilikauden päättymispäivän tase.
- Saman tilinavauksen kirjaaminen uudelleen ei muuta mitään.

## Siirto kesken tilikauden

Jos siirtopäivä on kesken tilikauden, syötä myös tuotto- ja kulutilien **saldot kauden alusta**. Silloin vastaavaa = vieras pääoma + oma pääoma + kauden tulos.

Siirtopäivän saldot eivät ole edellisen tilikauden tase, joten syötä vertailutietoja varten myös **edellisen tilikauden päättymispäivän tase** tasetilien sarakkeeseen *Edellinen tilikausi* (allekirjoitetusta tilinpäätöksestä; edellisen kauden tulos tilille `2090`). Sen on täsmättävä: vastaavaa = vieras pääoma + oma pääoma. Ilman sitä ensimmäisessä tilinpäätöksessä ei ole vertailutietoja ja vertailutietojen tarkistus on vahvistettava.

## Tilinavauksen korjaaminen

Avausvientiä ei voi peruuttaa päiväkirjasta kuten tavallista vientiä. Sen sijaan:

- **Ennen kirjaamista** muuta luonnosta ja esikatsele niin usein kuin tarpeen.
- **Kirjaamisen jälkeen** valitse *Korjaa tilinavausta*, muuta luonnosta ja kirjaa se **perustellen**. Vanha vienti peruutetaan ja sen avoimet erät mitätöidään. Jo maksetut erät ja tehdyt poistot on ensin peruttava.
- **Lukituksen jälkeen** (annettu ALV-ilmoitus, suljettu tilikausi tai käsin lukitus) korvaaminen estetään, kunnes pääkäyttäjä avaa kauden hallitusti.

## Vain saldoluettelo (ei suositella)

Jos aiempi järjestelmä ei pysty luettelemaan avoimia laskuja, tilit `1700`/`2800` voi avata pelkkinä saldoina erillisellä **"ei eritelty" -vahvistuksella**. Sovellus varoittaa näkyvästi: maksuja ei voi kohdistaa laskuihin, ja jokainen suoritus on kirjattava käsin. Tilinpäätöksen valmiustarkistus toistaa varoituksen.

## Uusi tai toimimaton yritys

Yritys, jolla ei ole siirrettävää, kirjaa **"Ei avaavia saldoja"** lyhyellä vahvistuksella, esim. *"Perustettu 1.2.2026, ei aiempia tapahtumia"*.

## Lähteet

- [Kirjanpitolaki 1336/1997 (Finlex)](https://www.finlex.fi/fi/laki/ajantasa/1997/19971336)
- [Vero — Arvonlisävero](https://www.vero.fi/yritykset-ja-yhteisot/verot-ja-maksut/arvonlisaverotus/)
