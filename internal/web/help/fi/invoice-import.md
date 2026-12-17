# Ostolaskun tuonti

**Ostot → Tuo lasku (PDF)** säästää näppäilyä: sovellus lukee toimittajan PDF-laskun ja ehdottaa oston tietoja. Päätät itse. Mitään ei kirjata ennen kuin olet tarkistanut jokaisen arvon, vahvistanut alkuperäisen tositteen ja kirjannut oston.

## Mitä sovellus lukee

Useimmissa sähköpostilla tulevissa PDF-laskuissa on **tekstikerros**: sanat on tallennettu tekstinä, joten voit valita ja kopioida niitä. Oletuksena sovellus lukee tekstin tällä palvelimella kiinteillä säännöillä eikä lähetä sitä mihinkään.

Jos ylläpitäjä on ottanut käyttöön **Asetukset → Avustaja → Käytä tätä tarjoajaa asiakirjojen käsittelyyn**, ladattu PDF lähetetään myös kyseiselle tarjoajalle, joka ehdottaa samat kentät (jokainen arvo merkitään matalan varmuuden arvoksi tarkistettavaksi). Tämän asetuksen ollessa päällä myös skannatut tai pelkät kuvat voi lukea, jos valittu malli tukee PDF-syötettä. Kytke asetus pois, jos haluat pitää kaikki asiakirjat palvelimella.

Se etsii:

- toimittajan nimen ja Y-tunnuksen
- laskun numeron, laskun päivämäärän ja eräpäivän
- valuutan, verottoman summan, ALV:n määrän, maksettavan summan ja ALV-kannan
- toimittajan IBANin ja viitenumeron

Jokaisesta ehdotuksesta näkyy laskun rivi, josta se löytyi, sen paikka (sivu ja rivi) ja varmuusprosentti.

## Skannatut ja valokuvatut laskut

Skannaus tai valokuva on vain kuva tekstistä. Sovellus **ei** tee tekstintunnistusta (OCR), joten se kertoo, ettei tekstikerrosta ole, eikä ehdota mitään. Syötä arvot itse alkuperäisestä. Sama koskee salasanalla suojattuja tai vioittuneita PDF-tiedostoja.

## Ehdotusten tarkistaminen

1. Avaa alkuperäinen tarkistussivulta ja vertaa jokaista arvoa siihen.
2. **Korostetuilla riveillä** varmuus on matala. Korjaa arvo tai merkitse tarkistaneesi sen.
3. Toimittaja, laskun päivämäärä, maksettava summa ja valuutta ovat pakollisia.
4. Jos veroton summa ja ALV eivät yhteensä ole maksettava summa, sovellus varoittaa. Se ei koskaan muuta lukuja täsmäämään: lue ne uudelleen laskulta.
5. Ostot kirjataan euroissa. Muunna ulkomaanvaluuttainen lasku ja aseta valuutaksi EUR.

Jokainen muutoksesi tallennetaan oston yhteyteen: PDF:stä luettu arvo, valitsemasi arvo, muuttaja ja ajankohta. Sovelluksen avustajan kautta täytetyt arvot merkitään **tekoälyavusteisiksi**, eikä avustaja voi kirjata mitään ilman hyväksyntääsi.

## Kaksoiskappaleet

Saman laskun maksaminen kahdesti on yleinen virhe. Jos ostolla tai toisella tuonnilla on sama toimittaja ja laskunumero tai sama toimittaja, päivämäärä ja summa, sovellus listaa sen. Avaa se ja vertaa. Jatkaminen vaatii perusteen, esimerkiksi että toimittaja lähetti erillisen laskun samalla numerolla. Täsmälleen saman tiedoston lataaminen uudelleen estetään, ja sovellus ohjaa olemassa olevaan luonnokseen tai ostoon.

## Tarkistuksen jälkeen

Tarkistuksen tallentaminen täyttää ostoluonnoksen. Valitse kulutili ja ALV-käsittely, vahvista alkuperäinen tosite ja kirjaa. Kirjattavan toimittajan, laskunumeron, päivämäärien ja summan on vastattava tarkistusta; muuta niitä tarvittaessa tarkistuksessa. Oston sivulla näkyy sen jälkeen, mistä kukin arvo on peräisin.

Säilytä alkuperäinen lasku lakisääteisen ajan ([ohje](/help/receipts-and-retention)).

## Lähteet

- [Kirjanpitolaki 1336/1997, 2 luku (Finlex)](https://www.finlex.fi/fi/laki/ajantasa/1997/19971336)
- [Vero: Arvonlisäverotus](https://www.vero.fi/yritykset-ja-yhteisot/verot-ja-maksut/arvonlisaverotus/)
