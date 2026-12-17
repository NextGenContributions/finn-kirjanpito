# Viitenumero, maksuehto ja viivästyskorko

Viitenumeron avulla tiliotteen maksu kohdistetaan oikeaan laskuun. Maksaja käyttää **yhtä** viitettä: kotimaista tai kansainvälistä RF-viitettä. Jätä viite tyhjäksi, niin se luodaan laskua annettaessa, tai anna käyttämätön kotimainen viite tai RF-viite oikealla tarkisteella. Kohdistaminen vahvistetaan itse, ja tiliotteen summan on vastattava avointa saldoa.

## Mitä laskulla näytetään

Asetuksissa määritetään viitteen runko, oletusmaksuehto (aluksi 14 kalenteripäivää), pankkitiedot ja mahdolliset verkkolaskutiedot. Luonnoksella voi määrittää toisen maksuajan tai eräpäivän. Viite, maksutiedot, eräpäivä ja maksuehto jäädytetään laskua annettaessa. Vanhat kappaleet eivät muutu. Hyvityslaskulla on oma viite, eikä se ole maksupyyntö.

Suomalaiselle IBAN-tilille maksettavan laskun **54-numeroinen virtuaaliviivakoodi** voidaan kopioida sitä tukevaan verkkopankkiin ([Finanssialan pankkiviivakoodiopas](https://www.finanssiala.fi/wp-content/uploads/2021/03/Pankkiviivakoodi-opas.pdf), versio 4 kotimaiselle tai 5 numeeriselle RF-viitteelle). Kyseessä ei ole graafinen viivakoodi. Koodia ei tulosteta ulkomaiselle tilille, kirjaimia sisältävälle RF-viitteelle, yli 999 999,99 euron laskulle eikä hyvityslaskulle. Finanssialan ohjeet: [kotimaisen viitteen rakenne](https://www.finanssiala.fi/wp-content/uploads/2021/03/kotimaisen_viitteen_rakenneohje.pdf) ja [RF-viitteen rakenne](https://www.finanssiala.fi/wp-content/uploads/2024/04/structure-of-the-rf-creditor-reference-iso-11649.pdf).

## Milloin viivästyskorko alkaa

Maksamaton lasku on myöhässä eräpäivää seuraavana päivänä. Oletus on viitekorko + **7 prosenttiyksikköä** ([korkolaki 633/1982](https://finlex.fi/fi/lainsaadanto/1982/633), 4, 5 ja 12 §). Lain tarkoittamissa kaupallisissa sopimuksissa voi valita **+8 prosenttiyksikköä** (4 a §). Laskulla näytetään myös laskupäivän korkotaso, jos se on saatavilla [Suomen Pankin korkohistoriasta](https://www.suomenpankki.fi/en/statistics/data-and-charts/mfi-balance-sheet/tables/rati-taulukot-en/viitekorko_en/) (2023–2026). Muuten näytetään vain koron laskentaperuste. Sovellettava viitekorko voi muuttua. Ohjelma ei laske eikä kirjaa korkoveloituksia.

## ALV:n maksaminen

ALV maksetaan eri tiedoilla: kopioi saaja, IBAN ja veronmaksuviite [OmaVerosta](https://www.vero.fi/en/businesses-and-corporations/taxes-and-charges/vat/how-to-find-the-information-needed-for-paying-vat-in-mytax/) asetusten ALV-maksutietoihin ja merkitse lähde sekä tarkistuspäivä. Älä käytä myyntilaskun viitenumeroa tai oman yrityksen tilinumeroa. Tarkista tiedot aina OmaVerosta ennen maksua. Maksuohje ei näy palautettavalle ALV:lle eikä silloin, kun tietoja ei ole. Ohjelma ei hae tietoja eikä käynnistä maksua.
