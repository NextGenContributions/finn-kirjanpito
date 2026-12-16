# Laskutussäännöt (arvonlisäverolaki)

Suomalainen myyntilasku on sekä maksupyyntö että virallinen kirjanpitotosite. Arvonlisäverolain (**1501/1993**) ja kirjanpitolain mukaan jokaisessa vahvistetussa laskussa on oltava pakolliset laskumerkinnät ja katkeamaton, aukoton juokseva numerointi.

## Pakolliset laskumerkinnät

1. **Laskun antamispäivä** sekä **toimituspäivä**, jos se poikkeaa laskun päiväyksestä. Anna toimituspäivä kenttään **Veron suoritusperuste**; se ratkaisee verokauden ja -kannan.
2. **Juokseva, yksilöllinen laskunumero** ilman aukkoja.
3. **Myyjän tiedot**: Yhtiön nimi, osoite, **Y-tunnus** sekä **ALV-tunnus (`FI12345678`)**, jos yhtiö on ALV-rekisterissä.
4. **Ostajan tiedot**: Asiakkaan nimi, osoite sekä ostajan **EU-ALV-tunnus**, kun myydään verottomia EU-palveluita käännetyllä verovelvollisuudella.
5. **Laskurivit**: Tavaran tai palvelun selkeä kuvaus, määrä sekä veroton yksikköhinta.
6. **Veron peruste ja ALV-erittely**: Veroton summa, sovellettu verokanta (`25,5 %`, `13,5 %`, `10 %` tai `0 %`) ja suoritettavan veron määrä euroina verokannoittain.
7. **Maksettava loppusumma** sekä maksutiedot (IBAN ja eräpäivä).
8. **Verottomuuden peruste 0 %-laskuilla**:
   - **EU B2B -palvelumyynti**: *Käännetty verovelvollisuus / Reverse charge (ALV 44 §, Dir 2006/112/EC Art. 196)*.
   - **Ei ALV-rekisterissä**: *Myyjä ei ole ALV-rekisterissä / Supplier is not VAT-registered (ALV 3 §)*.
   - **EU-tavaramyynti, vienti ja verottomat myynnit** saavat oman merkintänsä; verottomalla rivillä on oltava verottomuuden peruste. Ohjelma tulostaa merkinnän jokaiselle käytetylle ALV-koodille.

## Miksi numeroinnissa ei saa olla aukkoja

Lähetetyn laskun poistaminen jättää numerointiin aukon, mikä herättää verotarkastuksessa kysymyksen ilmoittamatta jätetyistä tuloista. Aukkojen estämiseksi tämän ohjelmiston **luonnoslaskuilla** ei ole vielä laskunumeroa, ja niitä voi muokata tai poistaa vapaasti. Vasta kun napsautat **Vahvista ja vie kirjanpitoon**, palvelin antaa seuraavan `YYYY-NNNN`-numeron ja luo muuttumattoman kirjanpitoviennin (`Debet 1700 / Kredit 4000 / Kredit 2960`).

## Virheellisen laskun korjaaminen

Vahvistettua laskua ei saa koskaan poistaa eikä ylikirjoittaa. Jos laskulla on väärä summa tai kauppa peruuntuu, tee laskusivulta **hyvityslasku** (**Hyvitä / vastakirjaus**). Se muodostaa uuden viitteen ja kumoavan vastakirjauksen säilyttäen alkuperäisen laskun arkistossa lain vaatimaksi 6 vuodeksi.

## Lähteet

- [Arvonlisäverolaki 1501/1993 (Finlex)](https://www.finlex.fi/fi/laki/ajantasa/1993/19931501)
- [Kirjanpitolaki 1336/1997 (Finlex)](https://www.finlex.fi/fi/laki/ajantasa/1997/19971336)
- [vatcalc — Finland VAT guide 2026](https://www.vatcalc.com/finland/finland-vat-guide/)
