# Vuosiarkisto ja sen tarkistaminen

**Tilinpäätös → Vuosiarkisto** tallentaa tilikaudesta itsenäisen ZIP-tiedoston, jonka voi lukea ja tarkistaa ilman tätä ohjelmaa. Säilytä se tarkisteineen erillään ohjelmasta.

## Mitä arkisto sisältää

- Päiväkirja, pääkirja ja saldoluettelo, myös vastakirjaukset, tilinavaus ja tilinpäätöskirjaus
- Tilikartta rooleineen ja ALV-oletuksineen sekä tilikauden tositteiden asiakkaat ja toimittajat
- Myyntilaskut ja hyvityslaskut jäädytettyine kopioineen (JSON-tiedot ja lähetetty HTML)
- Ostot tositelinkkeineen sekä **alkuperäiset liitetiedostot**
- ALV-ilmoitukset kaikkine versioineen, korjauksineen, maksuineen ja ilmoitustositteineen sekä yhteenvetoilmoitukset
- Tilinpäätösversiot, liitetiedot, vahvistus- ja ilmoitustiedot sekä tuloverolaskelmat
- Tiliotteet (alkuperäiset tiedostot) ja pankkitapahtumat
- Arkistoitujen tietojen muutosloki

Avustajan keskustelut ja muiden tilikausien tiedot eivät sisälly.

## Tarkistaminen

Jokainen tiedosto on lueteltu SHA-256-tarkisteineen tiedostoissa `SHA256SUMS` ja `manifest.json` sekä tietuemäärät. **Arkiston tarkiste** on tiedoston `SHA256SUMS` SHA-256. Sama kirjanpito tuottaa aina saman tarkisteen; vain manifestin luontiaika (`generated_at`) muuttuu.

Ilman ohjelmaa: pura ZIP ja aja `sha256sum -c SHA256SUMS` (macOS: `shasum -a 256 -c SHA256SUMS`). Jokaisen rivin on oltava OK. Tarkista sitten, että `sha256sum SHA256SUMS` on sama kuin arkistolistassa ja muutoslokissa näkyvä tarkiste. Vasta tämä vertailu osoittaa, ettei tiedostoja ja tarkisteita ole muutettu yhdessä.

Ohjelmassa: **Tarkista** tarkistaa tallennetun arkiston ja **Tarkista tiedosto** ladatun tai palautetun kopion. Palvelimella `finn-kirjanpito archive-verify TIEDOSTO.zip` tekee saman. Puuttuvat, muuttuneet tai ylimääräiset tiedostot ja poikkeavat määrät näytetään nimeltä. Arkiston `README.txt` kuvaa jokaisen tiedoston.

## Versiot ja poistaminen

Arkisto on tilannekuva. Luo uusi kirjanpidon muututtua ja säilytä aiemmat versiot. Jos alkuperäinen tiedosto puuttui tai oli muuttunut, se näytetään varoituksena; palauta se varmuuskopiosta ja arkistoi uudelleen.

Vain pääkäyttäjä voi poistaa arkistotiedoston, ja syy vaaditaan. Rivi, tarkiste, tekijä ja syy säilyvät listassa ja muutoslokissa.

## Kuinka kauan säilytetään (KPL 2:10)

Tositteet (kuitit, laskut, tiliotteet ja liiketapahtumiin liittyvä kirjeenvaihto) säilytetään **6 vuotta** sen vuoden lopusta, jonka aikana tilikausi on päättynyt. Tilinpäätös, toimintakertomus, kirjanpitokirjat, tililuettelo ja luettelo kirjanpitokirjoista säilytetään **10 vuotta** tilikauden päättymisestä. Arkistosivu näyttää molemmat päivät.

## Lähteet

- [Kirjanpitolaki 1336/1997, 2 luku 10 § (Finlex)](https://www.finlex.fi/fi/laki/ajantasa/1997/19971336)
- [Finrepo — Kuinka kauan kirjanpitoaineistoa säilytetään](https://finrepo.fi/en/accounting-11-how-long-accounting-records-should-be-retained-for)
