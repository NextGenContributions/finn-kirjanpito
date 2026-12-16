# Laskutussäännöt (arvonlisäverolaki)

Suomalainen myyntilasku on sekä maksupyyntö että virallinen kirjanpitotosite. Arvonlisäverolain (**1501/1993**) ja kirjanpitolain mukaan jokaisessa vahvistetussa laskussa on oltava pakolliset laskumerkinnät ja katkeamaton, aukoton juokseva numerointi.

## Pakolliset laskumerkinnät

1. **Laskun antamispäivä** sekä **toimituspäivä**, jos se poikkeaa laskun päiväyksestä. Anna luonnokselle **Toimituspäivä**; **Verollinen ajankohta (ALV-päivä)** ratkaisee verokauden ja -kannan. Jos toimituspäivää ei anneta, toimituspäiväksi tulostetaan verollinen ajankohta.
2. **Juokseva, yksilöllinen laskunumero** ilman aukkoja.
3. **Myyjän tiedot**: Yhtiön nimi, osoite, **Y-tunnus** sekä **ALV-tunnus (`FI` + Y-tunnuksen numerot, esim. `FI12345671`)**, jos yhtiö on ALV-rekisterissä.
4. **Ostajan tiedot**: Asiakkaan nimi ja osoite (osoitteen saa jättää pois vain enintään 400 euron yksinkertaistetusta laskusta) sekä ostajan **EU-ALV-tunniste** verottomassa yhteisömyynnissä (tavarat tai palvelut). Tunnisteen on oltava toisen jäsenvaltion muodoltaan kelvollinen ALV-tunniste (`DE123456789`); suomalaista `FI`-numeroa ei hyväksytä yhteisömyyntiin.
5. **Laskurivit**: Tavaran tai palvelun selkeä kuvaus, määrä sekä veroton yksikköhinta.
6. **Veron peruste ja ALV-erittely**: Veroton summa, sovellettu verokanta (`25,5 %`, `13,5 %`, `10 %` tai `0 %`) ja suoritettavan veron määrä euroina verokannoittain.
7. **Maksettava loppusumma** sekä maksutiedot (IBAN ja eräpäivä).
8. **Verottomuuden peruste 0 %-laskuilla**:
   - **EU B2B -palvelumyynti**: *Käännetty verovelvollisuus / Reverse charge (ALV 44 §, Dir 2006/112/EC Art. 196)*.
   - **Ei ALV-rekisterissä**: *Myyjä ei ole ALV-rekisterissä / Supplier is not VAT-registered (ALV 3 §)*.
   - **EU-tavaramyynti, vienti ja verottomat myynnit** saavat oman merkintänsä; verottomalla rivillä on oltava verottomuuden peruste. Ohjelma tulostaa merkinnän jokaiselle käytetylle ALV-koodille.

## Miksi numeroinnissa ei saa olla aukkoja

Annetun laskun poistaminen jättää numerointiin aukon, mikä herättää verotarkastuksessa kysymyksen ilmoittamatta jätetyistä tuloista. Aukkojen estämiseksi tämän ohjelmiston **luonnoslaskuilla** ei ole vielä laskunumeroa, ja niitä voi muokata tai poistaa vapaasti. Vasta kun napsautat **Anna ja kirjaa**, palvelin antaa seuraavan `YYYY-NNNN`-numeron ja luo muuttumattoman kirjanpitoviennin (`Debet 1700 / Kredit 4000 / Kredit 2960`).

## Mitä laskun antamisessa tapahtuu

Antaminen tarkistaa tilanteen lakisääteiset tiedot (myyjä, ostaja, päivämäärät, verokannoittainen erittely ja pakolliset maininnat). Jos jotain puuttuu tai se on virheellinen, laskusivu luettelee korjattavat kentät; mitään ei kirjata eikä numeroa käytetä.

Sen jälkeen ohjelma **jäädyttää annetun laskun tiedot** (osapuolet, päivämäärät, maksuehdot, valuutan, rivit, erittelyn ja mainintojen version) ja tallentaa muodostetun laskun SHA-256-tiivisteineen. Tuloste tehdään aina tästä kappaleesta, joten yrityksen tai asiakkaan tietojen myöhemmät muutokset eivät muuta sitä.

**Annettu ei tarkoita toimitettua.** Kirjaa jokainen toimitus (sähköposti, posti, verkkolasku) laskusivulla; siihen asti laskussa näkyy *Ei toimitettu*.

## Virheellisen laskun korjaaminen

Annettua laskua ei saa poistaa eikä ylikirjoittaa. Palautuksesta, alennuksesta tai peruutuksesta annetaan laskusivulta **hyvityslasku**: erillinen asiakirja, jonka numero on `VVVV-CNNNN`, joka viittaa alkuperäisen laskun numeroon ja päivään ja jossa on syy ja negatiiviset summat.

- Hyvitä kaikki jäljellä oleva tai vain osa riveistä (määrä tai summa riveittäin); koskaan ei enempää kuin on jäljellä, ja kaksoislähetys estetään.
- Jokainen hyvitetty rivi käyttää alkuperäisen rivin verokantaa ja verokohtelua.
- Alkuperäinen näkyy tilassa *Osittain hyvitetty* tai *Hyvitetty*; sen annettu kappale ei muutu. Maksettua laskua ei voi hyvittää täällä.

**Kaupallinen hyvitys** ilmoitetaan oman päivänsä ALV-kaudella. Jos alkuperäisen laskun kausi on jo ilmoitettu, päivää hyvityslasku avoimelle kaudelle; ilmoitettu veroilmoitus pysyy ennallaan. Jos alkuperäinen lasku oli **virheellinen**, valitse *Virheellisen laskun korjaus*: se kuuluu alkuperäiselle kaudelle, ja kun kausi on ilmoitettu, ohjelma ohjaa **korvaavaan ALV-ilmoitukseen**.

## Lähteet

- [Arvonlisäverolaki 1501/1993 (Finlex)](https://www.finlex.fi/fi/laki/ajantasa/1993/19931501)
- [Kirjanpitolaki 1336/1997 (Finlex)](https://www.finlex.fi/fi/laki/ajantasa/1997/19971336)
- [vatcalc — Finland VAT guide 2026](https://www.vatcalc.com/finland/finland-vat-guide/)
