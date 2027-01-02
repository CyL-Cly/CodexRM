/* GCC 16 links a generic manifest as an extra startup object. The app.rc
   resource supplies the application-specific manifest instead. */
SECTIONS { /DISCARD/ : { *default-manifest.o(.rsrc) } }
INSERT BEFORE .rsrc;
