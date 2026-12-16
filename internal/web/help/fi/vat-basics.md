# Arvonlisäveron (ALV) perusteet

Arvonlisävero (**ALV**) lisätään verollisiin myynteihin, ja liiketoiminnan ostojen ALV vähennetään. Erotus maksetaan Verohallinnolle tai palautetaan yritykselle.

## Suomen ALV-kannat

- **25,5 % (yleinen verokanta)**: Oletusverokanta palveluille, konsultoinnille, SaaS-palveluille, elektroniikalle ja useimmille tavaroille.
- **13,5 % (alennettu verokanta 1.1.2026 alkaen)**: Elintarvikkeet, ravintolapalvelut, kirjat, lääkkeet, henkilökuljetukset, majoituspalvelut sekä kulttuuri- ja urheilutapahtumien pääsymaksut.
- **10 % (alennettu verokanta)**: Tilatut sanoma- ja aikakauslehdet (laskettiin 10 prosenttiin vuonna 2026) sekä tietyt erikseen säädetyt palvelut.
- **0 %**: Tavaran vienti EU:n ulkopuolelle, EU-tavarakauppa sekä **käännetyn verovelvollisuuden EU-palvelumyynti** arvonlisäverovelvolliselle EU-yritykselle.

Verokannan ratkaisee **veron suoritusperuste (toimituspäivä)**: 24 % 31.8.2024 asti, sitten 25,5 %; 14 % 31.12.2025 asti, sitten 13,5 %. Jokainen rivi tarkistetaan suoritusperusteen mukaan, ja hyvityslasku käyttää alkuperäistä kantaa.

Rakentamis- ja romukaupan käännetty verovelvollisuus, maahantuonti, marginaaliverotus, maksuperusteinen ALV, ennakkolaskut ja matkatoimistojen marginaalijärjestelmä **eivät ole tuettuja** — hoida ne tilitoimiston kanssa. Luokittele ALV-tilien (1918/2960) muistiotositerivit ennen ilmoituksen vahvistamista.

## Rekisteröintiraja (20 000 €)

ALV-rekisteriin on ilmoittauduttava, kun kalenterivuoden liikevaihto ylittää **20 000 €**. Alarajahuojennus päättyi **1.1.2025**. Vapaaehtoinen rekisteröinti on B2B-yrityksille usein järkevää ostojen ALV-vähennysten vuoksi. Rekisteröimätön yhtiö ei lisää laskuihin ALV:tä eikä vähennä ostojen ALV:tä.

Anna käyttöönotossa tai asetuksissa **kirjanpidon alkupäivä** erillään ALV-rekisteröinnistä. Jos toimiva yhtiö rekisteröityy 15.8., aiemmat 6B- ja PRH-muistutukset säilyvät. Kolmannelle vuosineljännekselle lasketaan tapahtumat 15.8. alkaen tai kirjanpidon alkupäivästä, jos se on myöhemmin. Jos velvollisuus päättyy, pidä rekisteröinti valittuna ja anna viimeinen voimassaolopäivä. Molemmat rajapäivät sisältyvät jaksoon. Sen ulkopuolella myyntilaskulla näkyy ALV 0 % perusteluineen eikä ostoista vähennetä ALV:tä. Liikevaihtovaroitukset perustuvat kalenterivuoden myyntiin, eivät tilikauden tulokseen.

## Verokaudet ja määräpäivät

Oletusverokausi on **kuukausi**. Kalenterivuoden liikevaihdon perusteella voit hakea OmaVerossa harvempaa ilmoitusjaksoa:

- **Kuukausi** (kaikki yritykset): ilmoitus ja maksu **kohdekuukautta seuraavan toisen kuukauden 12. päivä** (esimerkiksi lokakuun 2026 ALV erääntyy 14.12.2026 viikonlopun vuoksi).
- **Neljännesvuosi** (liikevaihto **≤ 100 000 €**): eräpäivät 12.5., 12.8., 12.11. ja 12.2.
- **Vuosi** (liikevaihto **≤ 30 000 €**): eräpäivä **seuraavan vuoden helmikuun viimeinen päivä**.

Jos määräpäivä osuu viikonlopulle tai arkipyhälle, se siirtyy seuraavalle arkipäivälle. Myös hiljaiselta jaksolta on annettava **nollailmoitus** (*ei toimintaa*) ajoissa myöhästymismaksujen välttämiseksi.

## Mitä ilmoituksen kohdat tarkoittavat

ALV-sivu näyttää OmaVeron ilmoituksen kohdat virallisilla numeroilla. Syötä vain rivit, joilla on kohtanumero; muut rivit ovat selityksiä.

- **301–303**: kotimaan myynnin vero verokannoittain (25,5 %, 13,5 %, 10 %; aiemmin 24 % ja 14 %) sekä EU:n ulkopuolelta ostettujen palvelujen itse ilmoitettava vero.
- **305 / 306**: itse ilmoitettava vero EU-yrityksiltä ostetuista tavaroista / palveluista; **313 / 314** ovat niiden verottomat arvot.
- **307**: vähennettävä vero. Vähennyskelvoton vero (esim. edustuskulut) jää kuluksi.
- **308**: verot yhteensä (301–306) miinus 307; negatiivinen luku palautetaan.
- **309**: 0-verokannan alainen myynti, kuten vienti. Verosta vapautettua myyntiä ei ilmoiteta.
- **311 / 312**: EU-yrityksille verottomasti myydyt tavarat / palvelut; ilmoita ne myös yhteenvetoilmoituksella.
- **056**: nollailmoitus ("ei toimintaa").

Maahantuonnin, rakentamispalvelujen ja metalliromun kohdat (304, 310, 318–320) jäävät tyhjiksi.

Hyvityslasku on negatiivinen rivi sillä kaudella, jolle sen oma veropäivä osuu. Korjaa täsmäytyserot ja **vahvista**: sovellus jäädyttää version R0, siirtää vähennettävän ALV:n tilille 2960 ja lukitsee kauden. Tietoja ei lähetetä Verohallinnolle. Anna ilmoitus OmaVerossa ja kirjaa ALV-sivulle erikseen viite tai kuitti, hyväksyntä ja maksu tai palautus. Korjaus kirjataan yleensä avoimelle kaudelle. Korvaava ilmoitus vaatii pääkäyttäjän avauksen ja korjausversion (R1…). Vain erotus siirretään.

## Lähteet

- [Arvonlisäverolaki 1501/1993 (Finlex)](https://www.finlex.fi/fi/laki/ajantasa/1993/19931501)
- [Vero — ALV-rekisteröityminen](https://www.vero.fi/en/businesses-and-corporations/taxes-and-charges/vat/how-to-register-for-vat/)
- [Vero — Milloin ALV ilmoitetaan ja maksetaan](https://www.vero.fi/en/businesses-and-corporations/taxes-and-charges/vat/when-to-file-and-pay/)
- [Vero — Alarajahuojennus päättyi 1.1.2025](https://www.vero.fi/en/businesses-and-corporations/taxes-and-charges/vat/vat-relief-scheme/)
- [Vero — Arvonlisäveron ilmoitus- ja maksuohjeet](https://www.vero.fi/yritykset-ja-yhteisot/verot-ja-maksut/arvonlisaverotus/ilmoitus-ja-maksuohjeet/)
- [Vero — Tietuekuvaus VSRALVKV v1.10 (kohtien numerot)](https://www.vero.fi/contentassets/ef5905e0f5b74bcba89aa9ba9c34015d/verohallinto_tietuekuvaus_vsralvkv_290824.pdf)
